// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// FuzzServeHTTP sends arbitrary requests through the proxy. Whatever the
// request, the proxy must answer without panicking, must only ever call
// the configured host beneath the configured base path, and must only pass
// on a request that is a form post of an allowed grant type.
func FuzzServeHTTP(f *testing.F) {
	f.Add("POST", "/oauth/token", "a=b", formContentType, "grant_type=password&username=u&password=p", "")
	f.Add("POST", "/token", "", formContentType, "grant_type=client_credentials", "Basic Y2xpZW50OnNlY3JldA==")
	f.Add("GET", "/healthz", "", "", "", "")
	f.Add("POST", "/a/../../token", "", formContentType, "grant_type=password", "")
	f.Add("POST", "//evil.example/token", "", formContentType, "grant_type=password", "Bearer x")
	f.Add("POST", "/x?y#z/token", "q=%zz", formContentType, "grant_type=refresh_token&refresh_token=%", "")
	f.Add("PUT", "/token", "", "text/plain", "grant_type=authorization_code", "Basic !!!")
	f.Add("POST", "/@host/token", "", formContentType+"; charset=utf-8", "grant_type=password&grant_type=password", "")

	f.Fuzz(func(t *testing.T, method, path, query, contentType, body, authorization string) {
		provider := &fakeProvider{}
		p := newTestProxy(t, provider)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
		req.Method = method
		req.URL.Path = path
		req.URL.RawQuery = query
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}

		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)

		if rec.Code < 200 || rec.Code > 599 {
			t.Fatalf("status = %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}

		if provider.calls() == 0 {
			return
		}

		if provider.calls() != 1 {
			t.Fatalf("one request caused %d downstream calls", provider.calls())
		}
		if method != http.MethodPost {
			t.Fatalf("a %q request was passed downstream", method)
		}

		sent := provider.request(0)

		u, err := url.Parse(sent.url)
		if err != nil {
			t.Fatalf("downstream URL %q does not parse: %v", sent.url, err)
		}

		if u.Scheme != "https" || u.Host != "provider.example" || u.User != nil || u.Fragment != "" {
			t.Fatalf("downstream URL %q left the configured endpoint", sent.url)
		}
		if !strings.HasPrefix(u.Path, "/tenant/") || !strings.HasSuffix(u.Path, tokenSuffix) || strings.Contains(u.Path, "/../") {
			t.Fatalf("downstream path %q left the configured base path", u.Path)
		}
		if want, _, _ := strings.Cut(query, "#"); u.RawQuery != want {
			t.Fatalf("downstream query = %q, want %q", u.RawQuery, want)
		}

		form, err := url.ParseQuery(sent.body)
		if err != nil {
			t.Fatalf("downstream body %q is not a form: %v", sent.body, err)
		}

		grants := form["grant_type"]
		if len(grants) != 1 || (grants[0] != GrantPassword && grants[0] != GrantClientCredentials && grants[0] != GrantRefreshToken) {
			t.Fatalf("grant types %q were passed downstream", grants)
		}

		if auth := sent.header.Get("Authorization"); auth != "" && auth != authorization {
			t.Fatalf("Authorization %q was sent downstream, not the %q received", auth, authorization)
		}
	})
}

// FuzzTokenLifetime checks that no response body can make the expiry
// calculation panic or return a lifetime outside its bounds, and that
// replacing expires_in in a cached body changes nothing else and leaves
// valid JSON valid.
func FuzzTokenLifetime(f *testing.F) {
	for _, seed := range []string{
		`{"expires_in":3600}`, `{"expires_in":"3600"}`, `{"expires_in":1e400}`, `{"expires_in":-1}`,
		`{"expires_in":"NaN"}`, `{"expires_in":"+Inf"}`, `{"expires_in":0x10}`, `{"expires_in":{}}`, `[]`, ``,
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, body string) {
		life, ok := tokenLifetime([]byte(body))

		switch {
		case ok && (life <= 0 || life > 365*24*time.Hour):
			t.Fatalf("tokenLifetime(%q) = %v", body, life)
		case !ok && life != 0:
			t.Fatalf("tokenLifetime(%q) = %v without ok", body, life)
		}

		start, end, found := expiresInSpan([]byte(body))
		if !found {
			if ok {
				t.Fatalf("a lifetime was read from %q, but no expires_in was found", body)
			}

			return
		}

		if start < 0 || start >= end || end > len(body) {
			t.Fatalf("expiresInSpan(%q) = %d, %d", body, start, end)
		}

		if !ok {
			return
		}

		fetched := time.Now()
		e := entry{resp: &response{body: []byte(body), fetched: fetched}, life: life, start: start, end: end}
		aged := string(e.aged(fetched.Add(life / 2)).body)

		if !strings.HasPrefix(aged, body[:start]) || !strings.HasSuffix(aged, body[end:]) {
			t.Fatalf("ageing %q changed more than expires_in: %q", body, aged)
		}
		if json.Valid([]byte(body)) && !json.Valid([]byte(aged)) {
			t.Fatalf("ageing valid JSON %q made it invalid: %q", body, aged)
		}

		if again, ok := tokenLifetime([]byte(aged)); json.Valid([]byte(body)) && (!ok || again > life) {
			t.Fatalf("aged body %q reports %v, %v; the token had %v", aged, again, ok, life)
		}
	})
}
