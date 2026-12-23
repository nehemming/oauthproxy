// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"strings"
	"testing"
)

func validSettings() Settings {
	s := DefaultSettings()
	s.Endpoint = testEndpoint

	return s
}

func TestDefaultSettingsNeedOnlyAnEndpoint(t *testing.T) {
	t.Parallel()

	if err := DefaultSettings().Validate(); err == nil {
		t.Error("defaults without an endpoint were accepted")
	}

	if err := validSettings().Validate(); err != nil {
		t.Errorf("defaults with an endpoint were refused: %v", err)
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		adjust func(*Settings)
		want   string // part of the error, or blank when valid
	}{
		{"http endpoint", func(s *Settings) { s.Endpoint = "http://localhost:9000" }, ""},
		{"endpoint without scheme", func(s *Settings) { s.Endpoint = "provider.example" }, "http or https"},
		{"endpoint with other scheme", func(s *Settings) { s.Endpoint = "file:///etc/passwd" }, "http or https"},
		{"endpoint without host", func(s *Settings) { s.Endpoint = "https:///path" }, "must name a host"},
		{"endpoint with credentials", func(s *Settings) { s.Endpoint = "https://user:pw@provider.example" }, "must not contain credentials"},
		{"endpoint with query", func(s *Settings) { s.Endpoint = "https://provider.example?x=1" }, "query or fragment"},
		{"endpoint with fragment", func(s *Settings) { s.Endpoint = "https://provider.example#x" }, "query or fragment"},
		{"endpoint with escaped path", func(s *Settings) { s.Endpoint = "https://provider.example/a%2Fb" }, "escaped characters"},
		{"endpoint unparseable", func(s *Settings) { s.Endpoint = "https://pro vider.example" }, "not a valid URL"},

		{"no listen address", func(s *Settings) { s.ListenAddr = "" }, "no listen address"},
		{"listen address without port", func(s *Settings) { s.ListenAddr = "127.0.0.1" }, "not host:port"},
		{"localhost", func(s *Settings) { s.ListenAddr = "localhost:8090" }, ""},
		{"ipv6 loopback", func(s *Settings) { s.ListenAddr = "[::1]:8090" }, ""},
		{"all interfaces", func(s *Settings) { s.ListenAddr = ":8090" }, "refusing to serve plain HTTP"},
		{"unspecified address", func(s *Settings) { s.ListenAddr = "0.0.0.0:8090" }, "refusing to serve plain HTTP"},
		{"public address", func(s *Settings) { s.ListenAddr = "192.0.2.1:8090" }, "refusing to serve plain HTTP"},
		{"public address allowed", func(s *Settings) { s.ListenAddr, s.AllowPlainHTTP = "0.0.0.0:8090", true }, ""},
		{"public address with TLS", func(s *Settings) {
			s.ListenAddr, s.TLSCertFile, s.TLSKeyFile = "0.0.0.0:8090", "cert.pem", "key.pem"
		}, ""},
		{"certificate without key", func(s *Settings) { s.TLSCertFile = "cert.pem" }, "both a certificate file and a key file"},
		{"key without certificate", func(s *Settings) { s.TLSKeyFile = "key.pem" }, "both a certificate file and a key file"},

		{"zero cache TTL", func(s *Settings) { s.CacheTTL = 0 }, "cache TTL"},
		{"negative request timeout", func(s *Settings) { s.RequestTimeout = -1 }, "request timeout"},
		{"zero shutdown grace", func(s *Settings) { s.ShutdownGracePeriod = 0 }, "shutdown grace period"},
		{"zero pool", func(s *Settings) { s.PoolSize = 0 }, "pool size"},
		{"zero cache size", func(s *Settings) { s.MaxEntries = 0 }, "cache size"},
		{"no grant types", func(s *Settings) { s.GrantTypes = nil }, "at least one grant type"},
		{"blank grant type", func(s *Settings) { s.GrantTypes = []string{""} }, "cannot be blank"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := validSettings()
			tt.adjust(&s)

			err := s.Validate()

			switch {
			case tt.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tt.want != "" && err == nil:
				t.Errorf("accepted, want error containing %q", tt.want)
			case tt.want != "" && !strings.Contains(err.Error(), tt.want):
				t.Errorf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()

	err := Settings{}.Validate()
	if err == nil {
		t.Fatal("empty settings were accepted")
	}

	for _, want := range []string{"endpoint", "listen address", "cache TTL", "request timeout", "pool size"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestValidateDoesNotRepeatEndpointPassword(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{"https://user:hunter2@provider.example", "https://user:hunter2@pro vider"} {
		s := validSettings()
		s.Endpoint = endpoint

		err := s.Validate()
		if err == nil {
			t.Fatalf("%q was accepted", endpoint)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error repeats the password: %v", err)
		}
	}
}

func TestNewRefusesInvalidSettings(t *testing.T) {
	t.Parallel()

	if _, err := New(Settings{}); err == nil {
		t.Error("New accepted empty settings")
	}
}
