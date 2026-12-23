// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nehemming/oauthproxy/internal/proxy"
)

func noEnv(string) (string, bool) { return "", false }

func envFrom(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := env[name]

		return value, ok
	}
}

func TestEnvironmentNames(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		keyDownstream:     "OAP_SERVE_DOWNSTREAM",
		keyAddress:        "OAP_SERVE_ADDRESS",
		keyPort:           "OAP_SERVE_PORT",
		keyCacheTTL:       "OAP_SERVE_CACHETTL",
		keyTimeout:        "OAP_SERVE_TIMEOUT",
		keyShutdown:       "OAP_SERVE_SHUTDOWN",
		keyPoolSize:       "OAP_SERVE_POOLSIZE",
		keyGrantTypes:     "OAP_SERVE_GRANTTYPES",
		keyTLSCert:        "OAP_SERVE_TLSCERT",
		keyTLSKey:         "OAP_SERVE_TLSKEY",
		keyAllowPlainHTTP: "OAP_SERVE_ALLOWPLAINHTTP",
		keySilent:         "OAP_SERVE_SILENT",
	}

	settings := serveSettings()
	if len(settings) != len(want) {
		t.Fatalf("%d settings, want %d", len(settings), len(want))
	}

	for _, s := range settings {
		if s.env() != want[s.key] {
			t.Errorf("%s is read from %s, want %s", s.key, s.env(), want[s.key])
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	t.Parallel()

	settings := serveSettings()
	config := configFile{serveSection: {
		"port": {"1001", true}, "timeout": {"11", true}, "poolsize": {"5", true},
		"granttypes": {"", true}, // set to nothing, which is not the same as not set
		"address":    {},         // named with no value
	}}
	env := envFrom(map[string]string{"OAP_SERVE_PORT": "1002", "OAP_SERVE_TIMEOUT": "12", "OAP_SERVE_SHUTDOWN": ""})
	given := map[string]*flagValue{keyPort: {value: "1003", set: true}, keyTimeout: {}}

	values, err := resolve(settings, given, env, config)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]source{
		keyPort:     {"1003", "--port"},
		keyTimeout:  {"12", "OAP_SERVE_TIMEOUT"},
		keyPoolSize: {"5", "the configuration file"},
		keyShutdown: {"10", "the default"}, // a blank variable is not a value
		keyCacheTTL: {"15", "the default"},
		keyAddress:  {"127.0.0.1", "the default"},

		keyGrantTypes: {"", "the configuration file"},
	}

	for key, w := range want {
		if values[key] != w {
			t.Errorf("%s = %+v, want %+v", key, values[key], w)
		}
	}
}

func TestResolveRefusesUnknownNames(t *testing.T) {
	t.Parallel()

	settings := serveSettings()

	if _, err := resolve(settings, nil, noEnv, configFile{"server": {}}); err == nil ||
		!strings.Contains(err.Error(), `unknown section "server"`) {
		t.Errorf("unknown section: %v", err)
	}

	if _, err := resolve(settings, nil, noEnv, configFile{serveSection: {"prot": {"1", true}}}); err == nil ||
		!strings.Contains(err.Error(), `unknown setting "prot"`) {
		t.Errorf("unknown setting: %v", err)
	}
}

func TestBuildSettingsDefaults(t *testing.T) {
	t.Parallel()

	values, err := resolve(serveSettings(), nil, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}

	got, silent, err := buildSettings(values)
	if err != nil {
		t.Fatal(err)
	}

	want := proxy.DefaultSettings()

	if silent || got.ListenAddr != want.ListenAddr || got.CacheTTL != want.CacheTTL ||
		got.RequestTimeout != want.RequestTimeout || got.ShutdownGracePeriod != want.ShutdownGracePeriod ||
		got.PoolSize != want.PoolSize || got.AllowPlainHTTP || !slices.Equal(got.GrantTypes, want.GrantTypes) {
		t.Errorf("settings built from the defaults = %+v, want %+v", got, want)
	}
}

func TestBuildSettingsReadsEveryValue(t *testing.T) {
	t.Parallel()

	env := envFrom(map[string]string{
		"OAP_SERVE_DOWNSTREAM":     "https://provider.example",
		"OAP_SERVE_ADDRESS":        "::1",
		"OAP_SERVE_PORT":           "9443",
		"OAP_SERVE_CACHETTL":       "45s",
		"OAP_SERVE_TIMEOUT":        "7",
		"OAP_SERVE_SHUTDOWN":       "1m",
		"OAP_SERVE_POOLSIZE":       "8",
		"OAP_SERVE_GRANTTYPES":     "password, refresh_token",
		"OAP_SERVE_TLSCERT":        "cert.pem",
		"OAP_SERVE_TLSKEY":         "key.pem",
		"OAP_SERVE_ALLOWPLAINHTTP": "yes",
		"OAP_SERVE_SILENT":         "1",
	})

	values, err := resolve(serveSettings(), nil, env, nil)
	if err != nil {
		t.Fatal(err)
	}

	got, silent, err := buildSettings(values)
	if err != nil {
		t.Fatal(err)
	}

	switch {
	case !silent, !got.AllowPlainHTTP:
		t.Error("booleans were not read")
	case got.Endpoint != "https://provider.example", got.ListenAddr != "[::1]:9443":
		t.Errorf("endpoint %q, listen address %q", got.Endpoint, got.ListenAddr)
	case got.CacheTTL != 45*time.Second, got.RequestTimeout != 7*time.Second, got.ShutdownGracePeriod != time.Minute:
		t.Errorf("durations %v %v %v", got.CacheTTL, got.RequestTimeout, got.ShutdownGracePeriod)
	case got.PoolSize != 8, got.TLSCertFile != "cert.pem", got.TLSKeyFile != "key.pem":
		t.Errorf("pool %d, TLS %q %q", got.PoolSize, got.TLSCertFile, got.TLSKeyFile)
	case !slices.Equal(got.GrantTypes, []string{"password", "refresh_token"}):
		t.Errorf("grant types %q", got.GrantTypes)
	}
}

func TestBuildSettingsReportsEveryBadValue(t *testing.T) {
	t.Parallel()

	env := envFrom(map[string]string{
		"OAP_SERVE_PORT":     "70000",
		"OAP_SERVE_CACHETTL": "soon",
		"OAP_SERVE_POOLSIZE": "two",
		"OAP_SERVE_SILENT":   "maybe",
	})

	values, err := resolve(serveSettings(), map[string]*flagValue{keyTimeout: {value: "-5", set: true}}, env, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = buildSettings(values)
	if err == nil {
		t.Fatal("bad values were accepted")
	}

	for _, want := range []string{
		`invalid port "70000" from OAP_SERVE_PORT: value out of range`,
		`invalid cacheTTL "soon" from OAP_SERVE_CACHETTL: not a whole number or a duration`,
		`invalid poolSize "two" from OAP_SERVE_POOLSIZE: invalid syntax`,
		`invalid silent "maybe" from OAP_SERVE_SILENT: not true or false`,
		`invalid timeout "-5" from --timeout: out of range`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

func TestPortZeroIsRefused(t *testing.T) {
	t.Parallel()

	values, err := resolve(serveSettings(), map[string]*flagValue{keyPort: {value: "0", set: true}}, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := buildSettings(values); err == nil || !strings.Contains(err.Error(), "between 1 and 65535") {
		t.Errorf("port 0: %v", err)
	}
}

func TestParseDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		text string
		unit time.Duration
		want time.Duration
		ok   bool
	}{
		{"15", time.Minute, 15 * time.Minute, true},
		{"30", time.Second, 30 * time.Second, true},
		{"0", time.Second, 0, true},
		{"90s", time.Minute, 90 * time.Second, true},
		{"1h30m", time.Second, 90 * time.Minute, true},
		{"1.5", time.Minute, 0, false},
		{"-1", time.Minute, 0, false},
		{"9223372036854775807", time.Minute, 0, false},
		{"", time.Minute, 0, false},
		{"fast", time.Minute, 0, false},
	}

	for _, tt := range tests {
		got, err := parseDuration(tt.text, tt.unit)
		if got != tt.want || (err == nil) != tt.ok {
			t.Errorf("parseDuration(%q, %v) = %v, %v; want %v, ok %v", tt.text, tt.unit, got, err, tt.want, tt.ok)
		}
	}
}

func TestParseBool(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]bool{
		"true": true, "True": true, "1": true, "yes": true, "ON": true,
		"false": false, "0": false, "no": false, "Off": false,
	} {
		if got, err := parseBool(text); err != nil || got != want {
			t.Errorf("parseBool(%q) = %v, %v; want %v", text, got, err, want)
		}
	}

	for _, text := range []string{"", "maybe", "2"} {
		if _, err := parseBool(text); err == nil {
			t.Errorf("parseBool(%q) was accepted", text)
		}
	}
}

// syncBuffer is a buffer that the service can log to while the test waits.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// freePort returns a loopback port that was free a moment ago.
func freePort(t *testing.T) string {
	t.Helper()

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	_ = listener.Close()

	return port
}

// oneShot is a client that closes its connection after each request. A
// connection left open and unused would hold up the shutdown under test
// for the five seconds the HTTP server allows a new connection.
func oneShot(t *testing.T) *http.Client {
	t.Helper()

	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}
}

// waitHealthy waits for the service on the port to answer its health check.
func waitHealthy(t *testing.T, port string) {
	t.Helper()

	client := oneShot(t)
	deadline := time.Now().Add(15 * time.Second)

	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+port+proxy.HealthPath, nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("the service did not start: %v", err)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestServeCommandEndToEnd(t *testing.T) {
	workDir, _ := isolate(t)

	var calls atomic.Int32

	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"`+r.URL.Path+`","expires_in":3600}`)
	}))
	t.Cleanup(downstream.Close)

	// The port comes from the file, the downstream from the environment
	// and the timeout from a flag.
	port := freePort(t)
	writeFile(t, filepath.Join(workDir, ".oauthproxy"), "serve:\n  port: "+port+"\n  timeout: 999\n")
	t.Setenv("OAP_SERVE_DOWNSTREAM", downstream.URL+"/base")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var stdout, stderr syncBuffer

	exit := make(chan int, 1)
	go func() { exit <- Run(ctx, []string{"serve", "--timeout", "5s"}, &stdout, &stderr, "test") }()

	waitHealthy(t, port)

	client := oneShot(t)

	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:"+port+"/v1/token",
			strings.NewReader("grant_type=password&username=alice&password=pw"))
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "/base/v1/token") {
			t.Fatalf("status %d, body %q", resp.StatusCode, body)
		}
	}

	if got := calls.Load(); got != 1 {
		t.Errorf("downstream calls = %d, want 1", got)
	}

	cancel()

	select {
	case code := <-exit:
		if code != ExitOK {
			t.Errorf("exit code = %d, want %d; stderr:\n%s", code, ExitOK, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}

	logs := stderr.String()
	for _, want := range []string{"using configuration file", "listening", "shutdown complete"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log does not contain %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "pw") && strings.Contains(logs, "password=") {
		t.Errorf("log contains the posted form:\n%s", logs)
	}
	if stdout.String() != "" {
		t.Errorf("serve wrote to stdout: %q", stdout.String())
	}
}

func TestServeSilentWritesNothing(t *testing.T) {
	isolate(t)

	port := freePort(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var stdout, stderr syncBuffer

	exit := make(chan int, 1)
	go func() {
		exit <- Run(ctx, []string{"serve", "--silent", "--port", port, "--downstream", "http://127.0.0.1:1"}, &stdout, &stderr, "test")
	}()

	waitHealthy(t, port)
	cancel()

	if code := <-exit; code != ExitOK {
		t.Errorf("exit code = %d", code)
	}
	if stdout.String() != "" || stderr.String() != "" {
		t.Errorf("silent serve wrote %q and %q", stdout.String(), stderr.String())
	}
}

func TestServeCommandErrors(t *testing.T) {
	workDir, _ := isolate(t)

	bad := filepath.Join(workDir, "bad.yaml")
	writeFile(t, bad, "serve:\n  prot: 1\n")

	noGrants := filepath.Join(workDir, "no-grants.yaml")
	writeFile(t, noGrants, "serve:\n  downstream: https://p.example\n  grantTypes: []\n")

	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no downstream", []string{"serve"}, ExitError, "downstream endpoint cannot be blank"},
		{"unknown flag", []string{"serve", "--nope"}, ExitUsage, "flag provided but not defined"},
		{"extra argument", []string{"serve", "extra"}, ExitUsage, "serve takes no arguments"},
		{"bad port", []string{"serve", "--downstream", "https://p.example", "--port", "x"}, ExitError, `invalid port "x" from --port`},
		{"missing config", []string{"serve", "--config", filepath.Join(workDir, "none")}, ExitError, "configuration file"},
		{"config before command", []string{"--config", bad, "serve"}, ExitError, `unknown setting "prot"`},
		{"config after command", []string{"serve", "--config", bad}, ExitError, `unknown setting "prot"`},
		{"empty grant list in the file", []string{"serve", "--config", noGrants}, ExitError, "at least one grant type must be allowed"},
		{
			"empty grant list from the flag",
			[]string{"serve", "--downstream", "https://p.example", "--grant-types", ""},
			ExitError, "at least one grant type must be allowed",
		},
		{
			"plain http on all interfaces",
			[]string{"serve", "--downstream", "https://p.example", "--address", "0.0.0.0"},
			ExitError, "refusing to serve plain HTTP",
		},
		{
			"certificate without key",
			[]string{"serve", "--downstream", "https://p.example", "--tls-cert", "c.pem"},
			ExitError, "both a certificate file and a key file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), tt.args, &stdout, &stderr, "test")
			if code != tt.code || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("exit %d, stderr %q; want exit %d and %q", code, stderr.String(), tt.code, tt.want)
			}
		})
	}
}

func TestServeHelpListsEverySetting(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	if code := Run(t.Context(), []string{"serve", "--help"}, &stdout, &stderr, "test"); code != ExitOK {
		t.Fatalf("exit code = %d, stderr %q", code, stderr.String())
	}

	for _, s := range serveSettings() {
		for _, want := range []string{"--" + s.flag, s.env(), s.key} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("help does not mention %q", want)
			}
		}
	}
}
