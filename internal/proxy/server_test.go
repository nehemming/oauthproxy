// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// listen returns a listener on a free loopback port.
func listen(t *testing.T) net.Listener {
	t.Helper()

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	return listener
}

// provider starts a real downstream token endpoint that counts its calls.
func provider(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)

		if err := r.ParseForm(); err != nil || r.PostFormValue("password") != "pw-alice" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusUnauthorized)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, tokenJSON(int(n), 3600))
	}))
	t.Cleanup(server.Close)

	return server, &calls
}

// serve runs Serve in the background and returns a function that stops it
// and reports how it ended.
func serve(t *testing.T, listener net.Listener, settings Settings) (stop func() error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- Serve(ctx, listener, settings) }()

	stop = func() error {
		cancel()

		select {
		case err := <-done:
			done <- err // keep it for a second call

			return err
		case <-time.After(30 * time.Second):
			t.Fatal("Serve did not return")

			return nil
		}
	}

	t.Cleanup(func() { _ = stop() })

	return stop
}

// postToken posts a password grant to a running proxy.
func postToken(t *testing.T, client *http.Client, target string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target,
		strings.NewReader(passwordForm("alice").Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", formContentType)

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", target, err)
	}
	defer resp.Body.Close() //nolint:errcheck // test cleanup

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, string(body)
}

func TestServeEndToEnd(t *testing.T) {
	t.Parallel()

	downstream, calls := provider(t)
	listener := listen(t)

	settings := DefaultSettings()
	settings.Endpoint = downstream.URL + "/tenant"

	stop := serve(t, listener, settings)
	base := "http://" + listener.Addr().String()

	for i := range 3 {
		status, body := postToken(t, http.DefaultClient, base+"/oauth/token")
		if status != http.StatusOK || !strings.Contains(body, `"access_token":"token-1"`) {
			t.Fatalf("request %d: status %d, body %q", i, status, body)
		}
	}

	if got := calls.Load(); got != 1 {
		t.Errorf("downstream calls = %d, want 1", got)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+HealthPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("health status = %d", resp.StatusCode)
	}

	if err := stop(); err != nil {
		t.Errorf("Serve returned %v after a graceful stop", err)
	}

	if _, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String()); err == nil {
		t.Error("the port is still open after shutdown")
	}
}

func TestServeHTTPS(t *testing.T) {
	t.Parallel()

	downstream, _ := provider(t)
	certFile, keyFile, pool := selfSigned(t)
	listener := listen(t)

	settings := DefaultSettings()
	settings.Endpoint = downstream.URL
	settings.TLSCertFile = certFile
	settings.TLSKeyFile = keyFile

	stop := serve(t, listener, settings)

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	t.Cleanup(client.CloseIdleConnections)

	status, body := postToken(t, client, "https://"+listener.Addr().String()+"/token")
	if status != http.StatusOK || body != tokenJSON(1, 3600) {
		t.Fatalf("status %d, body %q", status, body)
	}

	// The same port must not answer plain HTTP with a token.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"http://"+listener.Addr().String()+"/token", strings.NewReader(passwordForm("alice").Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", formContentType)

	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			t.Error("a plain HTTP request to the HTTPS port was answered with a token")
		}
	}

	client.CloseIdleConnections()

	if err := stop(); err != nil {
		t.Errorf("Serve returned %v after a graceful stop", err)
	}
}

func TestServeRefusesOldTLS(t *testing.T) {
	t.Parallel()

	downstream, _ := provider(t)
	certFile, keyFile, pool := selfSigned(t)
	listener := listen(t)

	settings := DefaultSettings()
	settings.Endpoint = downstream.URL
	settings.TLSCertFile = certFile
	settings.TLSKeyFile = keyFile

	serve(t, listener, settings)

	//nolint:gosec // G402: the test offers old versions to see them refused
	dialer := &tls.Dialer{Config: &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS10,
		MaxVersion: tls.VersionTLS11,
	}}

	conn, err := dialer.DialContext(t.Context(), "tcp", listener.Addr().String())
	if err == nil {
		_ = conn.Close()

		t.Error("a TLS 1.1 handshake was accepted")
	}
}

func TestServeReportsBadCertificate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")

	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	settings := DefaultSettings()
	settings.Endpoint = testEndpoint
	settings.TLSCertFile = bad
	settings.TLSKeyFile = bad

	listener := listen(t)

	err := Serve(t.Context(), listener, settings)
	if err == nil || !strings.Contains(err.Error(), "TLS certificate") {
		t.Errorf("Serve = %v, want a certificate error", err)
	}

	if _, err := listener.Accept(); err == nil {
		t.Error("the listener was left open")
	}
}

func TestServeClosesListenerOnInvalidSettings(t *testing.T) {
	t.Parallel()

	listener := listen(t)

	if err := Serve(t.Context(), listener, Settings{}); err == nil {
		t.Error("Serve accepted empty settings")
	}

	if _, err := listener.Accept(); err == nil {
		t.Error("the listener was left open")
	}
}

func TestServeReturnsWhenTheListenerFails(t *testing.T) {
	t.Parallel()

	listener := listen(t)
	_ = listener.Close()

	settings := DefaultSettings()
	settings.Endpoint = testEndpoint

	if err := Serve(t.Context(), listener, settings); err == nil {
		t.Error("Serve returned nil on a closed listener")
	}
}

func TestShutdownWaitsForRequestsInProgress(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})

	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, tokenJSON(1, 3600))
	}))
	t.Cleanup(downstream.Close)

	listener := listen(t)

	settings := DefaultSettings()
	settings.Endpoint = downstream.URL

	stop := serve(t, listener, settings)

	type result struct {
		status int
		body   string
	}

	answered := make(chan result, 1)

	go func() {
		status, body := postToken(t, http.DefaultClient, "http://"+listener.Addr().String()+"/token")
		answered <- result{status, body}
	}()

	<-started

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()

	select {
	case err := <-stopped:
		t.Fatalf("Serve returned %v while a request was in progress", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)

	if got := <-answered; got.status != http.StatusOK || got.body != tokenJSON(1, 3600) {
		t.Errorf("the request in progress got status %d, body %q", got.status, got.body)
	}

	if err := <-stopped; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

func TestShutdownCutsOffRequestsAfterTheGracePeriod(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})

	downstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	t.Cleanup(downstream.Close)
	t.Cleanup(func() { close(release) })

	listener := listen(t)

	settings := DefaultSettings()
	settings.Endpoint = downstream.URL
	settings.ShutdownGracePeriod = 50 * time.Millisecond

	stop := serve(t, listener, settings)

	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"http://"+listener.Addr().String()+"/token", strings.NewReader(passwordForm("alice").Encode()))
		if err != nil {
			return
		}

		req.Header.Set("Content-Type", formContentType)

		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()

	<-started

	if err := stop(); err == nil {
		t.Error("Serve reported a clean shutdown although a request was cut off")
	}
}

func TestRunReportsListenFailure(t *testing.T) {
	t.Parallel()

	listener := listen(t)
	t.Cleanup(func() { _ = listener.Close() })

	settings := DefaultSettings()
	settings.Endpoint = testEndpoint
	settings.ListenAddr = listener.Addr().String() // already taken

	err := Run(t.Context(), settings)
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Errorf("Run = %v, want a listen error", err)
	}
}

func TestRunRefusesInvalidSettings(t *testing.T) {
	t.Parallel()

	if err := Run(t.Context(), Settings{}); err == nil {
		t.Error("Run accepted empty settings")
	}
}

func TestRunServesUntilCancelled(t *testing.T) {
	t.Parallel()

	// Find a free port, then give it up for Run to take.
	listener := listen(t)
	addr := listener.Addr().String()
	_ = listener.Close()

	settings := DefaultSettings()
	settings.Endpoint = testEndpoint
	settings.ListenAddr = addr

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- Run(ctx, settings) }()

	deadline := time.Now().Add(10 * time.Second)

	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+HealthPath, nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()

			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the service did not start: %v", err)
		}

		time.Sleep(10 * time.Millisecond)
	}

	cancel()

	if err := <-done; err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// selfSigned writes a certificate for 127.0.0.1 and its key to files, and
// returns their paths with a pool that trusts the certificate.
func selfSigned(t *testing.T) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "oauthproxy test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)

	return certFile, keyFile, pool
}
