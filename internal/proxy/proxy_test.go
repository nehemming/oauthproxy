// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRepeatedRequestIsServedFromCache(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{}
		p := newTestProxy(t, provider)
		defer p.Close()

		first := post(t, p, "/oauth/token", passwordForm("alice"))
		second := post(t, p, "/oauth/token", passwordForm("alice"))

		wantStatus(t, first, http.StatusOK)
		wantStatus(t, second, http.StatusOK)

		if provider.calls() != 1 {
			t.Fatalf("downstream calls = %d, want 1", provider.calls())
		}
		if first.Body.String() != tokenJSON(1, 3600) || second.Body.String() != first.Body.String() {
			t.Errorf("bodies differ or are wrong: %q then %q", first.Body, second.Body)
		}
		if got := first.Header().Get("Age"); got != "" {
			t.Errorf("fresh response has Age %q", got)
		}
		if got := second.Header().Get("Age"); got != "0" {
			t.Errorf("cached response has Age %q, want 0", got)
		}
	})
}

func TestCachedTokenReportsTheTimeItHasLeft(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		fresh string
		later string // the same response served 100 seconds on
	}{
		{
			"number",
			`{"access_token":"a","expires_in":3600,"scope":"x"}`,
			`{"access_token":"a","expires_in":3500,"scope":"x"}`,
		},
		{
			"string",
			`{"expires_in":"3600","access_token":"a"}`,
			`{"expires_in":"3500","access_token":"a"}`,
		},
		{
			"layout and other fields are kept byte for byte",
			"{\n  \"access_token\" : \"a\\u0062\",\n  \"expires_in\" :  3600.0 ,\n  \"n\": 1e3\n}\n",
			"{\n  \"access_token\" : \"a\\u0062\",\n  \"expires_in\" :  3500 ,\n  \"n\": 1e3\n}\n",
		},
		{
			"the last of a repeated name counts",
			`{"expires_in":1,"expires_in":3600}`,
			`{"expires_in":1,"expires_in":3500}`,
		},
		{
			"a nested name is not the token's",
			`{"meta":{"expires_in":5},"expires_in":3600}`,
			`{"meta":{"expires_in":5},"expires_in":3500}`,
		},
		{"no expiry", `{"access_token":"a"}`, `{"access_token":"a"}`},
		{"null expiry", `{"expires_in":null}`, `{"expires_in":null}`},
		{"not an object", `["expires_in",3600]`, `["expires_in",3600]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
					return reply(http.StatusOK, tt.fresh), nil
				}}
				p := newTestProxy(t, provider)
				defer p.Close()

				if got := post(t, p, "/token", passwordForm("alice")).Body.String(); got != tt.fresh {
					t.Errorf("fresh body = %q, want %q", got, tt.fresh)
				}

				time.Sleep(100 * time.Second)

				rec := post(t, p, "/token", passwordForm("alice"))
				if got := rec.Body.String(); got != tt.later {
					t.Errorf("body after 100s = %q, want %q", got, tt.later)
				}
				if provider.calls() != 1 || rec.Header().Get("Age") != "100" {
					t.Errorf("calls = %d, Age = %q; want a cached reply aged 100", provider.calls(), rec.Header().Get("Age"))
				}
			})
		})
	}
}

func TestEscapedPathIsRefused(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	// Each of these decodes to a path that would be sent on in a
	// different form from the one the client wrote.
	for target, want := range map[string]int{
		"/a%2Fb/token":          http.StatusBadRequest,
		"/a%2fb/token":          http.StatusBadRequest,
		"/%61/token":            http.StatusBadRequest,
		"/a/token%2F..%2Ftoken": http.StatusNotFound, // decodes to a path that climbs out
	} {
		if rec := post(t, p, target, passwordForm("alice")); rec.Code != want {
			t.Errorf("%s: status %d, want %d", target, rec.Code, want)
		}
	}

	if provider.calls() != 0 {
		t.Errorf("the provider was called %d times, want 0", provider.calls())
	}

	// An escape that survives unchanged is passed on as it came.
	rec := post(t, p, "/a%20b/token", passwordForm("alice"))
	wantStatus(t, rec, http.StatusOK)

	if got := provider.request(0).url; got != testEndpoint+"/a%20b/token" {
		t.Errorf("downstream URL = %q, want the escaped space kept", got)
	}
}

func TestTokenWithAnUnusableExpiryIsNotCached(t *testing.T) {
	t.Parallel()

	bodies := []string{
		`{"access_token":"a","expires_in":0}`,
		`{"access_token":"a","expires_in":-5}`,
		`{"access_token":"a","expires_in":"0"}`,
		`{"access_token":"a","expires_in":"soon"}`,
		`{"access_token":"a","expires_in":"NaN"}`,
		`{"access_token":"a","expires_in":0.0000000001}`,
		`{"access_token":"a","expires_in":[1]}`,
		`{"access_token":"a","expires_in":true}`,
	}

	for _, body := range bodies {
		t.Run(body, func(t *testing.T) {
			t.Parallel()

			provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
				return reply(http.StatusOK, body), nil
			}}
			p := newTestProxy(t, provider)

			for call := 1; call <= 2; call++ {
				rec := post(t, p, "/token", passwordForm("alice"))
				wantStatus(t, rec, http.StatusOK)

				if got := rec.Body.String(); got != body || rec.Header().Get("Age") != "" {
					t.Errorf("call %d: body %q, Age %q; want the provider's answer, not a cached one",
						call, got, rec.Header().Get("Age"))
				}
			}

			if provider.calls() != 2 {
				t.Errorf("the provider was asked %d times, want 2", provider.calls())
			}
		})
	}
}

func TestTokenLifeIsCountedFromWhenTheRequestWasSent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(20 * time.Second) // a provider that is slow to answer

			return reply(http.StatusOK, `{"expires_in":3600}`), nil
		}}
		p := newTestProxy(t, provider)
		defer p.Close()

		if got := post(t, p, "/token", passwordForm("alice")).Body.String(); got != `{"expires_in":3600}` {
			t.Errorf("fresh body = %q, want the provider's", got)
		}

		time.Sleep(80 * time.Second)

		rec := post(t, p, "/token", passwordForm("alice"))
		if got := rec.Body.String(); got != `{"expires_in":3500}` || rec.Header().Get("Age") != "100" {
			t.Errorf("body %q, Age %q; want 3500 seconds left at age 100", got, rec.Header().Get("Age"))
		}
		if provider.calls() != 1 {
			t.Errorf("the provider was asked %d times, want 1", provider.calls())
		}
	})
}

func TestTokenThatExpiredOnTheWayIsNotCached(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(20 * time.Second)

			return reply(http.StatusOK, `{"expires_in":10}`), nil
		}}
		p := newTestProxy(t, provider)
		defer p.Close()

		post(t, p, "/token", passwordForm("alice"))

		p.mu.Lock()
		kept := len(p.cache)
		p.mu.Unlock()

		if kept != 0 {
			t.Errorf("%d responses cached, want none: the token ran out before it arrived", kept)
		}

		if rec := post(t, p, "/token", passwordForm("alice")); rec.Header().Get("Age") != "" || provider.calls() != 2 {
			t.Errorf("Age %q after %d calls; want a second call to the provider", rec.Header().Get("Age"), provider.calls())
		}
	})
}

func TestCachedRefusalIsNotRewritten(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const body = `{"error":"invalid_grant","expires_in":3600}`

		provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
			return reply(http.StatusBadRequest, body), nil
		}}
		p := newTestProxy(t, provider)
		defer p.Close()

		post(t, p, "/token", passwordForm("alice"))
		time.Sleep(100 * time.Second)

		if got := post(t, p, "/token", passwordForm("alice")).Body.String(); got != body || provider.calls() != 1 {
			t.Errorf("cached refusal = %q after %d calls, want it unchanged after 1", got, provider.calls())
		}
	})
}

func TestCachedTokenNeverOverstatesTheTimeLeft(t *testing.T) {
	t.Parallel()

	t.Run("a token is served until a second before it expires", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
				return reply(http.StatusOK, `{"expires_in":10}`), nil
			}}
			p := newTestProxy(t, provider)
			defer p.Close()

			post(t, p, "/token", passwordForm("alice"))
			time.Sleep(8500 * time.Millisecond) // 1.5 seconds left

			got := post(t, p, "/token", passwordForm("alice")).Body.String()
			if got != `{"expires_in":1}` || provider.calls() != 1 {
				t.Errorf("at 8.5s: body %q after %d calls, want expires_in 1 from the cache", got, provider.calls())
			}

			time.Sleep(time.Second) // half a second left, which would be reported as one

			got = post(t, p, "/token", passwordForm("alice")).Body.String()
			if got != `{"expires_in":10}` || provider.calls() != 2 {
				t.Errorf("at 9.5s: body %q after %d calls, want a new token from the provider", got, provider.calls())
			}
		})
	})

	t.Run("a token that lasts a second or less is not cached", func(t *testing.T) {
		t.Parallel()

		for _, body := range []string{`{"expires_in":1}`, `{"expires_in":0.5}`} {
			synctest.Test(t, func(t *testing.T) {
				provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
					return reply(http.StatusOK, body), nil
				}}
				p := newTestProxy(t, provider)
				defer p.Close()

				post(t, p, "/token", passwordForm("alice"))
				time.Sleep(400 * time.Millisecond)

				rec := post(t, p, "/token", passwordForm("alice"))
				if rec.Body.String() != body || rec.Header().Get("Age") != "" || provider.calls() != 2 {
					t.Errorf("%s: body %q, Age %q after %d calls; want a second call to the provider",
						body, rec.Body.String(), rec.Header().Get("Age"), provider.calls())
				}
			})
		}
	})
}

func TestAgeIsMeasuredOnTheWallClock(t *testing.T) {
	t.Parallel()

	p := newTestProxy(t, &fakeProvider{})
	post(t, p, "/token", passwordForm("alice"))

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, e := range p.cache {
		// A time with a monotonic reading prints it as "m=+1.5".
		if strings.Contains(e.resp.fetched.String(), "m=") || strings.Contains(e.expiry.String(), "m=") {
			t.Errorf("entry times carry a monotonic reading: %v, %v", e.resp.fetched, e.expiry)
		}
	}
}

func TestTooManyRequestsInProgressAreRefused(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider)
		defer p.Close()

		p.maxFlights = 3

		var wg sync.WaitGroup
		for i := range p.maxFlights {
			wg.Go(func() { post(t, p, "/token", passwordForm("user"+strconv.Itoa(i))) })
		}

		synctest.Wait()

		// One more distinct request is refused; one that joins a call
		// already in progress is not.
		wantError(t, post(t, p, "/token", passwordForm("another")), http.StatusServiceUnavailable, errTemporarilyUnavailable)

		var joined *httptest.ResponseRecorder

		wg.Go(func() { joined = post(t, p, "/token", passwordForm("user0")) })

		synctest.Wait()
		close(provider.release)
		wg.Wait()

		wantStatus(t, joined, http.StatusOK)

		if provider.calls() > p.maxFlights {
			t.Errorf("downstream calls = %d, want at most %d", provider.calls(), p.maxFlights)
		}
	})
}

func TestWaitForASlotIsBounded(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider, func(s *Settings) {
			s.PoolSize = 1
			s.RequestTimeout = 5 * time.Second
		})
		defer p.Close()

		var (
			wg            sync.WaitGroup
			first, second *httptest.ResponseRecorder
		)

		wg.Go(func() { first = post(t, p, "/token", passwordForm("alice")) })
		synctest.Wait() // alice holds the only slot

		start := time.Now()

		wg.Go(func() { second = post(t, p, "/token", passwordForm("bob")) })
		wg.Wait()

		wantError(t, first, http.StatusGatewayTimeout, errTemporarilyUnavailable)
		wantError(t, second, http.StatusServiceUnavailable, errTemporarilyUnavailable)

		if waited := time.Since(start); waited != 5*time.Second {
			t.Errorf("the queued request waited %v, want 5s", waited)
		}
		if provider.calls() != 1 {
			t.Errorf("downstream calls = %d, want 1: the queued request should never have been sent", provider.calls())
		}
	})
}

func TestRequestIsForwardedAsReceived(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	form := passwordForm("alice")
	form.Set("audience", "https://api.example") // a parameter the proxy knows nothing about

	wantStatus(t, post(t, p, "/oauth/token?api-version=1", form), http.StatusOK)

	got := provider.request(0)

	if want := testEndpoint + "/oauth/token?api-version=1"; got.url != want {
		t.Errorf("url = %q, want %q", got.url, want)
	}
	if got.body != form.Encode() {
		t.Errorf("body = %q, want %q", got.body, form.Encode())
	}
	if ct := got.header.Get("Content-Type"); ct != formContentType {
		t.Errorf("Content-Type = %q", ct)
	}
	if auth := got.header.Get("Authorization"); auth != "" {
		t.Errorf("Authorization = %q, want none", auth)
	}
}

func TestBasicAuthIsForwardedAndOtherSchemesAreNot(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	form := url.Values{"grant_type": {GrantClientCredentials}}

	wantStatus(t, post(t, p, "/token", form, func(r *http.Request) { r.SetBasicAuth("client", "secret") }), http.StatusOK)
	wantStatus(t, post(t, p, "/token", form, func(r *http.Request) { r.Header.Set("Authorization", "Bearer abc") }), http.StatusOK)

	if auth := provider.request(0).header.Get("Authorization"); !strings.HasPrefix(auth, "Basic ") {
		t.Errorf("basic credentials were not forwarded: %q", auth)
	}
	if auth := provider.request(1).header.Get("Authorization"); auth != "" {
		t.Errorf("bearer header was forwarded: %q", auth)
	}
}

func TestDifferentRequestsDoNotShareAnAnswer(t *testing.T) {
	t.Parallel()

	variants := map[string]struct {
		target string
		change func(url.Values)
		basic  bool
	}{
		"username":      {change: func(f url.Values) { f.Set("username", "bob") }},
		"password":      {change: func(f url.Values) { f.Set("password", "other") }},
		"client secret": {change: func(f url.Values) { f.Set("client_secret", "other") }},
		"scope":         {change: func(f url.Values) { f.Set("scope", "openid") }},
		"extra field":   {change: func(f url.Values) { f.Set("audience", "x") }},
		"path":          {target: "/other/token"},
		"query":         {target: "/oauth/token?tenant=b"},
		"basic auth":    {basic: true},
	}

	for name, variant := range variants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			provider := &fakeProvider{}
			p := newTestProxy(t, provider)

			wantStatus(t, post(t, p, "/oauth/token", passwordForm("alice")), http.StatusOK)

			target, form := "/oauth/token", passwordForm("alice")
			if variant.target != "" {
				target = variant.target
			}
			if variant.change != nil {
				variant.change(form)
			}

			rec := post(t, p, target, form, func(r *http.Request) {
				if variant.basic {
					r.SetBasicAuth("client", "client-secret")
				}
			})
			wantStatus(t, rec, http.StatusOK)

			if provider.calls() != 2 {
				t.Errorf("downstream calls = %d, want 2: the second request was answered from the first", provider.calls())
			}
		})
	}
}

func TestFormOrderDoesNotMatter(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	send := func(body string) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/token", strings.NewReader(body))
		req.Header.Set("Content-Type", formContentType)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		wantStatus(t, rec, http.StatusOK)
	}

	send("grant_type=password&username=alice&password=pw")
	send("password=pw&username=alice&grant_type=password")

	if provider.calls() != 1 {
		t.Errorf("downstream calls = %d, want 1", provider.calls())
	}
}

func TestRefusedRequests(t *testing.T) {
	t.Parallel()

	form := passwordForm("alice").Encode()
	big := "grant_type=password&username=" + strings.Repeat("a", maxRequestBody)

	tests := []struct {
		name        string
		method      string
		target      string
		contentType string
		body        string
		status      int
		code        string
	}{
		{"not a token path", http.MethodPost, "/oauth/authorize", formContentType, form, http.StatusNotFound, errNotFound},
		{"root", http.MethodGet, "/", "", "", http.StatusNotFound, errNotFound},
		{"suffix without slash", http.MethodPost, "/mytoken", formContentType, form, http.StatusNotFound, errNotFound},
		{"parent directory", http.MethodPost, "/a/../../token", formContentType, form, http.StatusNotFound, errNotFound},
		{"double slash", http.MethodPost, "//evil.example/token", formContentType, form, http.StatusNotFound, errNotFound},
		{"current directory", http.MethodPost, "/./token", formContentType, form, http.StatusNotFound, errNotFound},
		{"get", http.MethodGet, "/oauth/token", "", "", http.StatusMethodNotAllowed, errInvalidRequest},
		{"put", http.MethodPut, "/oauth/token", formContentType, form, http.StatusMethodNotAllowed, errInvalidRequest},
		{"no content type", http.MethodPost, "/oauth/token", "", form, http.StatusBadRequest, errInvalidRequest},
		{"json body", http.MethodPost, "/oauth/token", "application/json", `{"grant_type":"password"}`, http.StatusBadRequest, errInvalidRequest},
		{"malformed form", http.MethodPost, "/oauth/token", formContentType, "grant_type=%zz", http.StatusBadRequest, errInvalidRequest},
		{"no grant type", http.MethodPost, "/oauth/token", formContentType, "username=alice", http.StatusBadRequest, errInvalidRequest},
		{"two grant types", http.MethodPost, "/oauth/token", formContentType, "grant_type=password&grant_type=refresh_token", http.StatusBadRequest, errInvalidRequest},
		{"grant type in query only", http.MethodPost, "/oauth/token?grant_type=password", formContentType, "username=alice", http.StatusBadRequest, errInvalidRequest},
		{"authorization code", http.MethodPost, "/oauth/token", formContentType, "grant_type=authorization_code&code=x", http.StatusBadRequest, errUnsupportedGrantType},
		{"device code", http.MethodPost, "/oauth/token", formContentType, "grant_type=urn:ietf:params:oauth:grant-type:device_code", http.StatusBadRequest, errUnsupportedGrantType},
		{"control character in query", http.MethodPost, "/oauth/token?a=\x7f", formContentType, form, http.StatusBadRequest, errInvalidRequest},
		{"body too large", http.MethodPost, "/oauth/token", formContentType, big, http.StatusRequestEntityTooLarge, errInvalidRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			provider := &fakeProvider{}
			p := newTestProxy(t, provider)

			req := httptest.NewRequestWithContext(t.Context(), tt.method, "/", strings.NewReader(tt.body))
			// Set the target without the cleaning NewRequest applies, as a
			// hostile client would send it.
			path, query, _ := strings.Cut(tt.target, "?")
			req.URL.Path, req.URL.RawQuery = path, query
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}

			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)

			wantError(t, rec, tt.status, tt.code)

			if provider.calls() != 0 {
				t.Errorf("a refused request reached the provider")
			}
		})
	}
}

func TestMethodNotAllowedNamesTheMethod(t *testing.T) {
	t.Parallel()

	p := newTestProxy(t, &fakeProvider{})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/token", nil)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if got := rec.Header().Get("Allow"); got != http.MethodPost {
		t.Errorf("Allow = %q, want POST", got)
	}
}

func TestAllowedGrantTypesAreConfigurable(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider, func(s *Settings) { s.GrantTypes = []string{GrantPassword} })

	wantStatus(t, post(t, p, "/token", passwordForm("alice")), http.StatusOK)
	wantError(t, post(t, p, "/token", url.Values{"grant_type": {GrantClientCredentials}}),
		http.StatusBadRequest, errUnsupportedGrantType)
	wantError(t, post(t, p, "/token", url.Values{"grant_type": {GrantRefreshToken}, "refresh_token": {"r"}}),
		http.StatusBadRequest, errUnsupportedGrantType)
}

func TestDefaultGrantTypes(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	forms := []url.Values{
		passwordForm("alice"),
		{"grant_type": {GrantClientCredentials}, "client_id": {"c"}, "client_secret": {"s"}},
		{"grant_type": {GrantRefreshToken}, "refresh_token": {"r1"}},
	}

	for _, form := range forms {
		wantStatus(t, post(t, p, "/token", form), http.StatusOK)
		wantStatus(t, post(t, p, "/token", form), http.StatusOK)
	}

	if provider.calls() != len(forms) {
		t.Errorf("downstream calls = %d, want %d", provider.calls(), len(forms))
	}
}

func TestHealth(t *testing.T) {
	t.Parallel()

	p := newTestProxy(t, &fakeProvider{})

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, HealthPath, nil))
		wantStatus(t, rec, http.StatusOK)
	}

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, HealthPath, nil))
	wantError(t, rec, http.StatusMethodNotAllowed, errInvalidRequest)
}

func TestWhichStatusesAreCached(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status int
		cached bool
	}{
		{http.StatusOK, true},
		{http.StatusCreated, true},
		{http.StatusFound, false},
		{http.StatusTemporaryRedirect, false},
		{http.StatusNotFound, true},
		{http.StatusBadRequest, true},
		{http.StatusUnauthorized, true},
		{http.StatusForbidden, true},
		{http.StatusTooManyRequests, false},
		{http.StatusInternalServerError, false},
		{http.StatusBadGateway, false},
		{http.StatusServiceUnavailable, false},
	}

	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			t.Parallel()

			provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
				return reply(tt.status, `{"error":"x"}`), nil
			}}
			p := newTestProxy(t, provider)

			wantStatus(t, post(t, p, "/token", passwordForm("alice")), tt.status)
			wantStatus(t, post(t, p, "/token", passwordForm("alice")), tt.status)

			want := 2
			if tt.cached {
				want = 1
			}

			if provider.calls() != want {
				t.Errorf("downstream calls = %d, want %d", provider.calls(), want)
			}
		})
	}
}

func TestOnlyChosenHeadersAreRelayed(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
		return reply(http.StatusUnauthorized, `{"error":"invalid_client"}`,
			"WWW-Authenticate", `Basic realm="x"`,
			"Retry-After", "5",
			"Set-Cookie", "session=abc",
			"X-RateLimit-Remaining", "3",
			"Cache-Control", "public, max-age=600",
		), nil
	}}
	p := newTestProxy(t, provider)

	for range 2 { // once fresh, once from the cache
		rec := post(t, p, "/token", passwordForm("alice"))
		wantStatus(t, rec, http.StatusUnauthorized)

		header := rec.Header()

		for name, want := range map[string]string{
			"Content-Type":           "application/json",
			"Www-Authenticate":       `Basic realm="x"`,
			"Retry-After":            "5",
			"Cache-Control":          "no-store",
			"Pragma":                 "no-cache",
			"X-Content-Type-Options": "nosniff",
			"Set-Cookie":             "",
			"X-Ratelimit-Remaining":  "",
		} {
			if got := header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	}
}

func TestMissingContentTypeDefaultsToJSON(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
		resp := reply(http.StatusOK, tokenJSON(1, 3600))
		resp.Header.Del("Content-Type")

		return resp, nil
	}}
	p := newTestProxy(t, provider)

	rec := post(t, p, "/token", passwordForm("alice"))
	if got := rec.Header().Get("Content-Type"); got != jsonContentType {
		t.Errorf("Content-Type = %q, want %q", got, jsonContentType)
	}
}

func TestRedirectIsRelayedAndNotFollowed(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
		return reply(http.StatusTemporaryRedirect, "", "Location", "https://elsewhere.example/token"), nil
	}}
	p := newTestProxy(t, provider)

	rec := post(t, p, "/token", passwordForm("alice"))
	wantStatus(t, rec, http.StatusTemporaryRedirect)

	if provider.calls() != 1 {
		t.Errorf("downstream calls = %d, want 1: the redirect was followed", provider.calls())
	}
	if got := rec.Header().Get("Location"); got != "https://elsewhere.example/token" {
		t.Errorf("Location = %q: the caller cannot tell where the redirect points", got)
	}
}

func TestDownstreamFailureIsBadGatewayAndNotCached(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
		if call == 1 {
			return nil, errors.New("connection refused")
		}

		return reply(http.StatusOK, tokenJSON(call, 3600)), nil
	}}
	p := newTestProxy(t, provider)

	wantError(t, post(t, p, "/token", passwordForm("alice")), http.StatusBadGateway, errServerError)
	wantStatus(t, post(t, p, "/token", passwordForm("alice")), http.StatusOK)
}

func TestOversizedResponseIsBadGatewayAndNotCached(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
		return reply(http.StatusOK, strings.Repeat("x", maxResponseBody+1)), nil
	}}
	p := newTestProxy(t, provider)

	wantError(t, post(t, p, "/token", passwordForm("alice")), http.StatusBadGateway, errServerError)
	wantError(t, post(t, p, "/token", passwordForm("alice")), http.StatusBadGateway, errServerError)

	if provider.calls() != 2 {
		t.Errorf("downstream calls = %d, want 2", provider.calls())
	}
}

// brokenBody is a response body that fails part of the way through.
type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (brokenBody) Close() error             { return nil }

func TestBrokenResponseIsBadGatewayAndNotCached(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
		resp := reply(http.StatusOK, tokenJSON(call, 3600))
		if call == 1 {
			resp.Body = brokenBody{}
		}

		return resp, nil
	}}
	p := newTestProxy(t, provider)

	wantError(t, post(t, p, "/token", passwordForm("alice")), http.StatusBadGateway, errServerError)
	wantStatus(t, post(t, p, "/token", passwordForm("alice")), http.StatusOK)
}

func TestResponseAtTheSizeLimitIsRelayed(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("x", maxResponseBody)
	provider := &fakeProvider{handler: func(int, *http.Request) (*http.Response, error) {
		return reply(http.StatusOK, body), nil
	}}
	p := newTestProxy(t, provider)

	rec := post(t, p, "/token", passwordForm("alice"))
	wantStatus(t, rec, http.StatusOK)

	if rec.Body.Len() != len(body) {
		t.Errorf("body length = %d, want %d", rec.Body.Len(), len(body))
	}
}

// blockingProvider answers only when released, or when the request is
// abandoned.
type blockingProvider struct {
	fakeProvider

	release chan struct{}
}

func newBlockingProvider() *blockingProvider {
	b := &blockingProvider{release: make(chan struct{})}
	b.handler = func(call int, r *http.Request) (*http.Response, error) {
		select {
		case <-b.release:
			return reply(http.StatusOK, tokenJSON(call, 3600)), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}

	return b
}

func TestConcurrentRequestsShareOneDownstreamCall(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider)
		defer p.Close()

		const clients = 25

		var wg sync.WaitGroup

		bodies := make([]string, clients)
		for i := range clients {
			wg.Go(func() {
				bodies[i] = post(t, p, "/token", passwordForm("alice")).Body.String()
			})
		}

		synctest.Wait() // every client is now waiting on the one call
		close(provider.release)
		wg.Wait()

		if provider.calls() != 1 {
			t.Errorf("downstream calls = %d, want 1", provider.calls())
		}

		for i, body := range bodies {
			if body != tokenJSON(1, 3600) {
				t.Errorf("client %d got %q", i, body)
			}
		}
	})
}

func TestFailureIsSharedButNotRemembered(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
			if call == 1 {
				<-release

				return reply(http.StatusServiceUnavailable, `{"error":"down"}`), nil
			}

			return reply(http.StatusOK, tokenJSON(call, 3600)), nil
		}}
		p := newTestProxy(t, provider)
		defer p.Close()

		var wg sync.WaitGroup

		codes := make([]int, 5)
		for i := range codes {
			wg.Go(func() { codes[i] = post(t, p, "/token", passwordForm("alice")).Code })
		}

		synctest.Wait()
		close(release)
		wg.Wait()

		for i, code := range codes {
			if code != http.StatusServiceUnavailable {
				t.Errorf("client %d got %d, want 503", i, code)
			}
		}

		wantStatus(t, post(t, p, "/token", passwordForm("alice")), http.StatusOK)

		if provider.calls() != 2 {
			t.Errorf("downstream calls = %d, want 2", provider.calls())
		}
	})
}

func TestPoolSizeLimitsConcurrentDownstreamCalls(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const (
			pool    = 2
			clients = 9
		)

		var active, peak atomic.Int32

		provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
			now := active.Add(1)
			for {
				seen := peak.Load()
				if now <= seen || peak.CompareAndSwap(seen, now) {
					break
				}
			}

			time.Sleep(time.Second)
			active.Add(-1)

			return reply(http.StatusOK, tokenJSON(call, 3600)), nil
		}}
		p := newTestProxy(t, provider, func(s *Settings) { s.PoolSize = pool })
		defer p.Close()

		var wg sync.WaitGroup
		for i := range clients {
			wg.Go(func() { post(t, p, "/token", passwordForm("user"+strconv.Itoa(i))) })
		}
		wg.Wait()

		if provider.calls() != clients {
			t.Errorf("downstream calls = %d, want %d", provider.calls(), clients)
		}
		if got := peak.Load(); got != pool {
			t.Errorf("peak concurrent downstream calls = %d, want %d", got, pool)
		}
	})
}

func TestEntryExpiresAfterTheTTL(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{}
		p := newTestProxy(t, provider, func(s *Settings) { s.CacheTTL = 10 * time.Minute })
		defer p.Close()

		post(t, p, "/token", passwordForm("alice"))

		time.Sleep(10*time.Minute - time.Second)

		rec := post(t, p, "/token", passwordForm("alice"))
		if provider.calls() != 1 {
			t.Fatalf("downstream calls = %d before the TTL, want 1", provider.calls())
		}
		if got := rec.Header().Get("Age"); got != "599" {
			t.Errorf("Age = %q, want 599", got)
		}

		time.Sleep(time.Second)

		rec = post(t, p, "/token", passwordForm("alice"))
		if provider.calls() != 2 {
			t.Fatalf("downstream calls = %d after the TTL, want 2", provider.calls())
		}
		if rec.Body.String() != tokenJSON(2, 3600) {
			t.Errorf("body after the TTL = %q", rec.Body)
		}
	})
}

func TestEntryExpiresBeforeItsToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		expiresIn int
		keep      time.Duration // how long the entry is served
	}{
		{"longer than the TTL", 3600, DefaultCacheTTL},
		{"shorter than the TTL", 600, 600*time.Second - expiryMargin},
		{"short lived", 100, 90 * time.Second},
		{"very short lived", 10, 9 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
					return reply(http.StatusOK, tokenJSON(call, tt.expiresIn)), nil
				}}
				p := newTestProxy(t, provider)
				defer p.Close()

				post(t, p, "/token", passwordForm("alice"))

				time.Sleep(tt.keep - time.Millisecond)
				post(t, p, "/token", passwordForm("alice"))

				if provider.calls() != 1 {
					t.Fatalf("downstream calls = %d just before expiry, want 1", provider.calls())
				}

				time.Sleep(time.Millisecond)
				post(t, p, "/token", passwordForm("alice"))

				if provider.calls() != 2 {
					t.Fatalf("downstream calls = %d at expiry, want 2", provider.calls())
				}
			})
		})
	}
}

func TestTokenLifetime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		body string
		want time.Duration
		ok   bool
	}{
		{`{"expires_in":3600}`, time.Hour, true},
		{`{"expires_in":"3600"}`, time.Hour, true},
		{`{"expires_in":1.5}`, 1500 * time.Millisecond, true},
		{`{"expires_in":1e30}`, 365 * 24 * time.Hour, true},
		{`{"expires_in":0}`, 0, false},
		{`{"expires_in":-5}`, 0, false},
		{`{"expires_in":null}`, 0, false},
		{`{"expires_in":"soon"}`, 0, false},
		{`{"expires_in":"NaN"}`, 0, false},
		{`{"expires_in":"Inf"}`, 365 * 24 * time.Hour, true},
		{`{"expires_in":"-Inf"}`, 0, false},
		{`{"expires_in":0.0000000001}`, 0, false},
		{`{"expires_in":[1]}`, 0, false},
		{`{"access_token":"x"}`, 0, false},
		{`not json`, 0, false},
		{``, 0, false},
	}

	for _, tt := range tests {
		got, ok := tokenLifetime([]byte(tt.body))
		if got != tt.want || ok != tt.ok {
			t.Errorf("tokenLifetime(%s) = %v, %v; want %v, %v", tt.body, got, ok, tt.want, tt.ok)
		}
	}
}

func TestDownstreamTimeoutIsGatewayTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider, func(s *Settings) { s.RequestTimeout = 5 * time.Second })
		defer p.Close()

		start := time.Now()
		rec := post(t, p, "/token", passwordForm("alice"))

		wantError(t, rec, http.StatusGatewayTimeout, errTemporarilyUnavailable)

		if waited := time.Since(start); waited != 5*time.Second {
			t.Errorf("waited %v, want 5s", waited)
		}
	})
}

func TestCloseAbandonsCallsAndRefusesNewOnes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider)

		var (
			wg  sync.WaitGroup
			rec *httptest.ResponseRecorder
		)

		wg.Go(func() { rec = post(t, p, "/token", passwordForm("alice")) })

		synctest.Wait()
		p.Close()
		wg.Wait()

		wantError(t, rec, http.StatusServiceUnavailable, errTemporarilyUnavailable)
		wantError(t, post(t, p, "/token", passwordForm("bob")), http.StatusServiceUnavailable, errTemporarilyUnavailable)

		p.Close() // closing twice is allowed
	})
}

func TestDepartedClientDoesNotLoseTheTokenForOthers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := newBlockingProvider()
		p := newTestProxy(t, provider)
		defer p.Close()

		ctx, cancel := context.WithCancel(t.Context())

		var (
			wg  sync.WaitGroup
			rec *httptest.ResponseRecorder
		)

		wg.Go(func() {
			//nolint:contextcheck // the request is given a context of its own, to cancel
			rec = post(t, p, "/token", passwordForm("alice"), func(r *http.Request) {
				*r = *r.WithContext(ctx)
			})
		})

		synctest.Wait()
		cancel()
		wg.Wait()

		wantError(t, rec, http.StatusServiceUnavailable, errTemporarilyUnavailable)

		close(provider.release)
		synctest.Wait()

		next := post(t, p, "/token", passwordForm("alice"))
		wantStatus(t, next, http.StatusOK)

		if provider.calls() != 1 || next.Header().Get("Age") == "" {
			t.Errorf("the call started by the departed client was not kept: calls %d, Age %q",
				provider.calls(), next.Header().Get("Age"))
		}
	})
}

func TestCacheSizeIsCapped(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{}
		p := newTestProxy(t, provider, func(s *Settings) { s.MaxEntries = 3 })
		defer p.Close()

		for _, user := range []string{"a", "b", "c", "d"} {
			post(t, p, "/token", passwordForm(user))
			time.Sleep(time.Second)
		}

		if got := cacheLen(p); got != 3 {
			t.Fatalf("cache holds %d entries, want 3", got)
		}

		// The entry nearest its expiry made way for the newest.
		post(t, p, "/token", passwordForm("d"))
		post(t, p, "/token", passwordForm("b"))

		if provider.calls() != 4 {
			t.Errorf("downstream calls = %d, want 4: b and d should still be cached", provider.calls())
		}

		post(t, p, "/token", passwordForm("a"))

		if provider.calls() != 5 {
			t.Errorf("downstream calls = %d, want 5: a should have been evicted", provider.calls())
		}
	})
}

func TestEvictionPrefersExpiredEntries(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
			life := 3600
			if call <= 2 {
				life = 10 // the first two expire almost at once
			}

			return reply(http.StatusOK, tokenJSON(call, life)), nil
		}}
		p := newTestProxy(t, provider, func(s *Settings) { s.MaxEntries = 3 })
		defer p.Close()

		for _, user := range []string{"a", "b", "c"} {
			post(t, p, "/token", passwordForm(user))
		}

		time.Sleep(30 * time.Second)
		post(t, p, "/token", passwordForm("d"))

		if got := cacheLen(p); got != 2 {
			t.Errorf("cache holds %d entries, want 2: c and d", got)
		}
	})
}

func TestSweeperRemovesExpiredEntries(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newTestProxy(t, &fakeProvider{}, func(s *Settings) { s.CacheTTL = 90 * time.Second })
		defer p.Close()

		post(t, p, "/token", passwordForm("alice"))

		time.Sleep(sweepInterval)
		synctest.Wait()

		if got := cacheLen(p); got != 1 {
			t.Fatalf("cache holds %d entries after one sweep, want 1", got)
		}

		time.Sleep(sweepInterval)
		synctest.Wait()

		if got := cacheLen(p); got != 0 {
			t.Errorf("cache holds %d entries after expiry, want 0", got)
		}
	})
}

func cacheLen(p *Proxy) int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.cache)
}

func TestSecretsAreNotLogged(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
		switch call {
		case 1:
			return reply(http.StatusOK, `{"access_token":"issued-token-value","expires_in":3600}`), nil
		case 2:
			return nil, &url.Error{Op: "Post", URL: "https://provider.example/token?client_secret=query-secret", Err: errors.New("boom")}
		default:
			return reply(http.StatusUnauthorized, `{"error":"invalid_grant"}`), nil
		}
	}}
	p := newTestProxy(t, provider, func(s *Settings) {
		s.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})

	form := url.Values{
		"grant_type":    {GrantPassword},
		"username":      {"alice"},
		"password":      {"form-password"},
		"client_secret": {"form-secret"},
	}

	post(t, p, "/token", form)
	post(t, p, "/token", form)
	post(t, p, "/token?client_secret=query-secret", form, func(r *http.Request) { r.SetBasicAuth("client", "basic-secret") })
	post(t, p, "/token", url.Values{"grant_type": {"bogus-grant"}, "password": {"form-password"}})
	post(t, p, "/token", url.Values{"grant_type": {GrantRefreshToken}, "refresh_token": {"refresh-secret"}})

	if logs.Len() == 0 {
		t.Fatal("nothing was logged")
	}

	for _, secret := range []string{
		"form-password", "form-secret", "basic-secret", "query-secret", "refresh-secret", "issued-token-value",
	} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log contains %q:\n%s", secret, logs.String())
		}
	}
}

func TestLoggable(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", maxLoggedPath-1)

	tests := []struct{ path, want string }{
		{"/oauth/token", "/oauth/token"},
		{"/a\nlevel=ERROR msg=forged\r\n/token", "/alevel=ERROR msg=forged/token"},
		{long + "b", long + "b"},
		{long + "bc", long + "b..."},
		{long + "\u00e9z", long + "..."}, // the cut would fall inside the two bytes of the accented letter
	}

	for _, tt := range tests {
		if got := loggable(tt.path); got != tt.want {
			t.Errorf("loggable(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestRequestPathCannotForgeALogEntry(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	provider := &fakeProvider{handler: func(call int, _ *http.Request) (*http.Response, error) {
		if call == 1 {
			return nil, errors.New("boom")
		}

		return reply(http.StatusOK, tokenJSON(call, 3600)), nil
	}}
	p := newTestProxy(t, provider, func(s *Settings) {
		s.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})

	forged := "/x\nlevel=ERROR msg=forged/" + strings.Repeat("y", 100_000) + "/token"

	send := func(form url.Values) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(form.Encode()))
		req.URL.Path = forged
		req.Header.Set("Content-Type", formContentType)
		p.ServeHTTP(httptest.NewRecorder(), req)
	}

	send(passwordForm("alice"))                         // fails downstream
	send(passwordForm("alice"))                         // answered
	send(url.Values{"grant_type": {"unsupported-one"}}) // refused

	if logs.Len() == 0 {
		t.Fatal("nothing was logged")
	}

	for line := range strings.Lines(logs.String()) {
		if !strings.HasPrefix(line, "time=") {
			t.Errorf("a log line does not start as an entry: %q", line[:min(len(line), 80)])
		}
		if len(line) > 2*maxLoggedPath+200 {
			t.Errorf("a log line is %d bytes long", len(line))
		}
	}
}

func TestCacheKeyDependsOnTheProcessKey(t *testing.T) {
	t.Parallel()

	tr := &tokenRequest{path: "/token", form: "grant_type=password&password=pw&username=alice"}

	a := newTestProxy(t, &fakeProvider{})
	b := newTestProxy(t, &fakeProvider{})

	first, again := a.key(tr), a.key(tr)

	if first != again {
		t.Error("the same request hashed two ways in one proxy")
	}
	if first == b.key(tr) {
		t.Error("two proxies hashed a request alike: the key is not random")
	}
}

func TestCacheKeyKeepsFieldsApart(t *testing.T) {
	t.Parallel()

	p := newTestProxy(t, &fakeProvider{})

	// The same bytes, divided differently between the fields.
	a := p.key(&tokenRequest{path: "/a/token", query: "x=1", form: "grant_type=password"})
	b := p.key(&tokenRequest{path: "/a/tokenx", query: "=1", form: "grant_type=password"})
	c := p.key(&tokenRequest{path: "/a/token", query: "x=1grant_type", form: "=password"})

	if a == b || a == c || b == c {
		t.Error("requests with the same bytes in different fields share a key")
	}
}

func TestPlainHTTPEndpointIsWarnedAbout(t *testing.T) {
	t.Parallel()

	for endpoint, warn := range map[string]bool{
		"https://provider.example":    false,
		"http://localhost:9000":       false,
		"http://127.0.0.1:9000":       false,
		"http://provider.example/abc": true,
	} {
		var logs bytes.Buffer

		newTestProxy(t, &fakeProvider{}, func(s *Settings) {
			s.Endpoint = endpoint
			s.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		})

		if got := strings.Contains(logs.String(), "plain HTTP"); got != warn {
			t.Errorf("%s: warned = %v, want %v", endpoint, got, warn)
		}
	}
}
