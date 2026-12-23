// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestIsTokenPath(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"/token":                        true,
		"/oauth/token":                  true,
		"/oauth2/default/v1/token":      true,
		"/tenant/oauth2/v2.0/token":     true,
		"/realms/r/protocol/oidc/token": true,
		"":                              false,
		"/":                             false,
		"token":                         false,
		"a/token":                       false,
		"0/token":                       false,
		"*":                             false,
		"/tokens":                       false,
		"/token/":                       false,
		"/mytoken":                      false,
		"/token/introspect":             false,
		"/../token":                     false,
		"/a/../token":                   false,
		"/a/./token":                    false,
		"/a//token":                     false,
		"//host/token":                  false,
	}

	for path, want := range tests {
		if got := isTokenPath(path); got != want {
			t.Errorf("isTokenPath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestDownstreamURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		endpoint string
		path     string
		query    string
		want     string
	}{
		{"https://provider.example", "/token", "", "https://provider.example/token"},
		{"https://provider.example/", "/token", "", "https://provider.example/token"},
		{"https://provider.example/tenant", "/v1/token", "", "https://provider.example/tenant/v1/token"},
		{"https://provider.example/tenant/", "/v1/token", "a=b&c=d", "https://provider.example/tenant/v1/token?a=b&c=d"},
		{"http://localhost:9000/base", "/token", "", "http://localhost:9000/base/token"},
		// Characters with a meaning in a URL stay part of the path.
		{"https://provider.example", "/a?b#c/token", "", "https://provider.example/a%3Fb%23c/token"},
		{"https://provider.example", "/a b/token", "", "https://provider.example/a%20b/token"},
		{"https://provider.example", "/@evil.example/token", "", "https://provider.example/@evil.example/token"},
	}

	for _, tt := range tests {
		p := newTestProxy(t, &fakeProvider{}, func(s *Settings) { s.Endpoint = tt.endpoint })

		got := p.downstreamURL(&tokenRequest{path: tt.path, query: tt.query})
		if got.String() != tt.want {
			t.Errorf("downstreamURL(%q + %q ? %q) = %q, want %q", tt.endpoint, tt.path, tt.query, got, tt.want)
		}
	}
}

func TestEncodedPathCannotReachAnotherHostOrQuery(t *testing.T) {
	t.Parallel()

	provider := &fakeProvider{}
	p := newTestProxy(t, provider)

	// %3F is "?" and %23 is "#": decoded, they must not start a query or
	// a fragment in the downstream URL.
	wantStatus(t, post(t, p, "/x%3Fadmin=1%23/token", passwordForm("alice")), http.StatusOK)

	sent, err := url.Parse(provider.request(0).url)
	if err != nil {
		t.Fatal(err)
	}

	if sent.Host != "provider.example" || sent.RawQuery != "" || sent.Fragment != "" {
		t.Errorf("downstream URL = %q: the path escaped", sent)
	}
	if !strings.HasPrefix(sent.Path, "/tenant/") {
		t.Errorf("downstream path = %q, want it under /tenant/", sent.Path)
	}
}
