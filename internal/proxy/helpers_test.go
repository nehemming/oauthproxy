// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const testEndpoint = "https://provider.example/tenant"

// capturedRequest is a request the proxy sent downstream.
type capturedRequest struct {
	url    string
	header http.Header
	body   string
}

// fakeProvider stands in for the downstream provider. It records every
// request and answers with handler, or with a fresh token when handler is
// nil.
type fakeProvider struct {
	mu       sync.Mutex
	requests []capturedRequest
	handler  func(call int, r *http.Request) (*http.Response, error)
}

func (f *fakeProvider) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.requests = append(f.requests, capturedRequest{url: r.URL.String(), header: r.Header.Clone(), body: string(body)})
	call := len(f.requests)
	handler := f.handler
	f.mu.Unlock()

	if handler == nil {
		return reply(http.StatusOK, tokenJSON(call, 3600)), nil
	}

	return handler(call, r)
}

func (f *fakeProvider) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.requests)
}

func (f *fakeProvider) request(i int) capturedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.requests[i]
}

// reply builds a downstream response. Headers are given as name, value
// pairs.
func reply(status int, body string, headers ...string) *http.Response {
	header := http.Header{"Content-Type": {"application/json"}}
	for i := 0; i+1 < len(headers); i += 2 {
		header.Add(headers[i], headers[i+1])
	}

	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// tokenJSON is the token response of the nth downstream call.
func tokenJSON(n, expiresIn int) string {
	return fmt.Sprintf(`{"access_token":"token-%d","token_type":"Bearer","expires_in":%d}`, n, expiresIn)
}

// newTestProxy returns a proxy in front of provider. It is closed when the
// test ends.
func newTestProxy(t *testing.T, provider http.RoundTripper, adjust ...func(*Settings)) *Proxy {
	t.Helper()

	settings := DefaultSettings()
	settings.Endpoint = testEndpoint
	settings.Transport = provider

	for _, fn := range adjust {
		fn(&settings)
	}

	p, err := New(settings)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	t.Cleanup(p.Close)

	return p
}

// passwordForm is a password grant for the given user.
func passwordForm(user string) url.Values {
	return url.Values{
		"grant_type":    {GrantPassword},
		"username":      {user},
		"password":      {"pw-" + user},
		"client_id":     {"client"},
		"client_secret": {"client-secret"},
		"scope":         {"openid profile"},
	}
}

// post sends a form to the handler and returns what it answered.
func post(t *testing.T, h http.Handler, target string, form url.Values, adjust ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", formContentType)

	for _, fn := range adjust {
		fn(req)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// wantStatus fails the test unless rec has the status.
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()

	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %q", rec.Code, status, rec.Body.String())
	}
}

// wantError fails the test unless rec is an error reply with the code.
func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	wantStatus(t, rec, status)

	if got := rec.Body.String(); !strings.Contains(got, `"error":"`+code+`"`) {
		t.Fatalf("body = %s, want error %q", got, code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}
