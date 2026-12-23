// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// tokenEndpoint is a provider that accepts one password grant and records
// how each request presented the client credentials.
type tokenEndpoint struct {
	mu sync.Mutex

	// acceptBodyOnly makes the provider refuse credentials in the header.
	acceptBodyOnly bool

	styles []string
	scopes []string
}

func (e *tokenEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()

	// In the header the ID and secret are form encoded, as RFC 6749
	// section 2.3.1 requires.
	id, secret, inHeader := r.BasicAuth()
	style := authHeader
	if inHeader {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		style, id, secret = authBody, r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}

	e.mu.Lock()
	e.styles = append(e.styles, style)
	e.scopes = append(e.scopes, r.PostFormValue("scope"))
	bodyOnly := e.acceptBodyOnly
	e.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")

	switch {
	case bodyOnly && inHeader:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
	case r.PostFormValue("grant_type") != "password", r.PostFormValue("username") != "alice",
		r.PostFormValue("password") != "pw", id != "client id", secret != "s&cret":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	default:
		_, _ = io.WriteString(w, `{"access_token":"issued","token_type":"Bearer"}`)
	}
}

func (e *tokenEndpoint) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]string(nil), e.styles...)
}

// writeCredentials writes a credentials file and returns its path.
func writeCredentials(t *testing.T, api map[string]any) string {
	t.Helper()

	data, err := json.Marshal(map[string]any{"api": api})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), ".secrets.json")
	writeFile(t, path, string(data))

	return path
}

func goodCredentials(tokenURL string) map[string]any {
	return map[string]any{
		"tokenUrl":     tokenURL,
		"username":     "alice",
		"password":     "pw",
		"clientId":     "client id",
		"clientSecret": "s&cret",
		"scopes":       []string{"openid", "profile"},
	}
}

func TestRequestPrintsTheResponse(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"request", writeCredentials(t, goodCredentials(server.URL+"/token"))}, &stdout, &stderr, "test")

	if code != ExitOK || stderr.String() != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if want := `{"access_token":"issued","token_type":"Bearer"}` + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if got := endpoint.seen(); len(got) != 1 || got[0] != authHeader {
		t.Errorf("credentials were sent as %q, want the header once", got)
	}
	if endpoint.scopes[0] != "openid profile" {
		t.Errorf("scope = %q", endpoint.scopes[0])
	}
}

func TestRequestAcceptsTheOldFieldNames(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(&tokenEndpoint{})
	t.Cleanup(server.Close)

	// The names as the first release of the tool wrote them.
	path := writeCredentials(t, map[string]any{
		"tokenURL": server.URL, "username": "alice", "password": "pw", "clientid": "client id", "clientsecret": "s&cret",
	})

	var stdout, stderr bytes.Buffer

	if code := Run(t.Context(), []string{"request", path}, &stdout, &stderr, "test"); code != ExitOK {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
}

func TestRequestFallsBackToTheBody(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{acceptBodyOnly: true}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"request", writeCredentials(t, goodCredentials(server.URL))}, &stdout, &stderr, "test")

	if code != ExitOK || !strings.Contains(stdout.String(), "issued") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if got := endpoint.seen(); len(got) != 2 || got[0] != authHeader || got[1] != authBody {
		t.Errorf("credentials were sent as %q, want header then body", got)
	}
}

func TestRequestHonoursAuthStyle(t *testing.T) {
	t.Parallel()

	for _, style := range []string{authHeader, authBody} {
		endpoint := &tokenEndpoint{acceptBodyOnly: true}
		server := httptest.NewServer(endpoint)
		t.Cleanup(server.Close)

		creds := goodCredentials(server.URL)
		creds["authStyle"] = style

		var stdout, stderr bytes.Buffer

		code := Run(t.Context(), []string{"request", writeCredentials(t, creds)}, &stdout, &stderr, "test")

		if got := endpoint.seen(); len(got) != 1 || got[0] != style {
			t.Errorf("authStyle %q: credentials were sent as %q", style, got)
		}
		if want := map[string]int{authHeader: ExitError, authBody: ExitOK}[style]; code != want {
			t.Errorf("authStyle %q: exit %d, want %d", style, code, want)
		}
	}
}

func TestRequestFailureShowsTheResponseAndFails(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	creds := goodCredentials(server.URL)
	creds["password"] = "wrong-password"

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"request", writeCredentials(t, creds)}, &stdout, &stderr, "test")

	if code != ExitError {
		t.Errorf("exit %d, want %d", code, ExitError)
	}
	if !strings.Contains(stdout.String(), "invalid_grant") || !strings.Contains(stderr.String(), "400 Bad Request") {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	if got := endpoint.seen(); len(got) != 1 {
		t.Errorf("a wrong password was sent %d times, want once: %q", len(got), got)
	}
	if strings.Contains(stderr.String(), "wrong-password") || strings.Contains(stderr.String(), "s&cret") {
		t.Errorf("stderr repeats a secret: %q", stderr.String())
	}
}

func TestClientRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusUnauthorized, `{"error":"invalid_client"}`, true},
		{http.StatusUnauthorized, ``, true},
		{http.StatusUnauthorized, `not json`, true},
		{http.StatusUnauthorized, `{}`, true},
		{http.StatusUnauthorized, `{"error":"invalid_grant"}`, false},
		{http.StatusUnauthorized, `{"error":"unauthorized_client"}`, false},
		{http.StatusBadRequest, `{"error":"invalid_client","error_description":"x"}`, true},
		{http.StatusBadRequest, `{"error":"invalid_grant"}`, false},
		{http.StatusBadRequest, `not json`, false},
		{http.StatusForbidden, `{"error":"access_denied"}`, false},
		{http.StatusOK, `{"access_token":"x"}`, false},
	}

	for _, tt := range tests {
		if got := clientRefused(tt.status, []byte(tt.body)); got != tt.want {
			t.Errorf("clientRefused(%d, %s) = %v, want %v", tt.status, tt.body, got, tt.want)
		}
	}
}

func TestRequestRefusesAnOversizedResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", maxTokenResponse+1))
	}))
	t.Cleanup(server.Close)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"request", writeCredentials(t, goodCredentials(server.URL))}, &stdout, &stderr, "test")

	if code != ExitError || stdout.Len() != 0 || !strings.Contains(stderr.String(), "too large") {
		t.Errorf("exit %d, %d bytes on stdout, stderr %q", code, stdout.Len(), stderr.String())
	}
}

func TestRequestDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	var followed bool

	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	t.Cleanup(target.Close)

	server := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	t.Cleanup(server.Close)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"request", writeCredentials(t, goodCredentials(server.URL))}, &stdout, &stderr, "test")

	if code != ExitError || followed {
		t.Errorf("exit %d, redirect followed: %v", code, followed)
	}
}

func TestRequestErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	notJSON := filepath.Join(dir, "notjson")
	writeFile(t, notJSON, `{"api": {"password": "leaky-secret", `)

	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no file", []string{"request"}, ExitUsage, "request takes one argument"},
		{"two files", []string{"request", "a", "b"}, ExitUsage, "request takes one argument"},
		{"unknown flag", []string{"request", "--nope", "a"}, ExitUsage, "flag provided but not defined"},
		{"bad timeout", []string{"request", "--timeout", "0s", "a"}, ExitUsage, "timeout must be greater than zero"},
		{"missing file", []string{"request", filepath.Join(dir, "none")}, ExitError, "credentials file"},
		{"not json", []string{"request", notJSON}, ExitError, "is not valid JSON"},
		{"no url", []string{"request", writeCredentials(t, map[string]any{"username": "a"})}, ExitError, "tokenUrl must be"},
		{"file url", []string{"request", writeCredentials(t, goodCredentials("file:///etc/passwd"))}, ExitError, "tokenUrl must be"},
		{
			"bad auth style",
			[]string{"request", writeCredentials(t, map[string]any{"tokenUrl": "http://127.0.0.1:1", "authStyle": "query"})},
			ExitError, "authStyle must be",
		},
		{
			"unreachable",
			[]string{"request", writeCredentials(t, goodCredentials("http://127.0.0.1:1/token?key=query-secret"))},
			ExitError, "token request:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), tt.args, &stdout, &stderr, "test")
			if code != tt.code || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("exit %d, stderr %q; want exit %d and %q", code, stderr.String(), tt.code, tt.want)
			}

			for _, secret := range []string{"leaky-secret", "query-secret", "s&cret"} {
				if strings.Contains(stderr.String(), secret) {
					t.Errorf("stderr repeats %q: %q", secret, stderr.String())
				}
			}
		})
	}
}

func TestRequestWarnsAboutReadableCredentials(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("file modes do not describe access on Windows")
	}

	server := httptest.NewServer(&tokenEndpoint{})
	t.Cleanup(server.Close)

	path := writeCredentials(t, goodCredentials(server.URL))

	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // the test needs a file others can read
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer

	if code := Run(t.Context(), []string{"request", path}, &stdout, &stderr, "test"); code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "can be read by other users") {
		t.Errorf("no warning for a file with mode 0644: %q", stderr.String())
	}
}

func TestRequestHelp(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	if code := Run(t.Context(), []string{"request", "--help"}, &stdout, &stderr, "test"); code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "credentials-file") || stderr.String() != "" {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}
