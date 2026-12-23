// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Defaults used by DefaultSettings.
const (
	DefaultListenAddr          = "127.0.0.1:8090"
	DefaultCacheTTL            = 15 * time.Minute
	DefaultRequestTimeout      = 30 * time.Second
	DefaultShutdownGracePeriod = 10 * time.Second
	DefaultPoolSize            = 2
	DefaultMaxEntries          = 1024
)

// Grant types the proxy can cache. Each is a request that the provider
// answers the same way every time it is sent, within the life of a token.
const (
	GrantPassword          = "password"
	GrantClientCredentials = "client_credentials"
	GrantRefreshToken      = "refresh_token"
)

// Settings configures the proxy service.
type Settings struct {
	// Endpoint is the base URL of the downstream token provider. The path
	// of each inbound request is appended to it.
	Endpoint string

	// ListenAddr is the host and port the service listens on.
	ListenAddr string

	// TLSCertFile and TLSKeyFile name a PEM certificate and its private
	// key. When both are set the service listens for HTTPS and not HTTP.
	TLSCertFile string
	TLSKeyFile  string

	// AllowPlainHTTP permits listening for HTTP on an address that is not
	// a loopback address. Without it such a configuration is refused,
	// because credentials would cross the network unencrypted.
	AllowPlainHTTP bool

	// CacheTTL is the longest a downstream response stays in the cache.
	CacheTTL time.Duration

	// RequestTimeout bounds each request to the downstream provider.
	RequestTimeout time.Duration

	// ShutdownGracePeriod is how long in-flight requests are given to
	// finish once shutdown starts.
	ShutdownGracePeriod time.Duration

	// PoolSize is the number of downstream requests allowed at once.
	PoolSize int

	// MaxEntries caps the number of cached responses.
	MaxEntries int

	// GrantTypes lists the grant_type values the proxy accepts.
	GrantTypes []string

	// Logger receives the service's log records. Nil discards them.
	Logger *slog.Logger

	// Transport sends the downstream requests. Nil selects a transport
	// with the service's own timeouts and TLS settings.
	Transport http.RoundTripper
}

// DefaultSettings returns the default settings for the service. The
// endpoint has no default and must be set before the settings are valid.
func DefaultSettings() Settings {
	return Settings{
		ListenAddr:          DefaultListenAddr,
		CacheTTL:            DefaultCacheTTL,
		RequestTimeout:      DefaultRequestTimeout,
		ShutdownGracePeriod: DefaultShutdownGracePeriod,
		PoolSize:            DefaultPoolSize,
		MaxEntries:          DefaultMaxEntries,
		GrantTypes:          []string{GrantPassword, GrantClientCredentials, GrantRefreshToken},
	}
}

// Validate reports every problem with the settings, joined into one error.
func (s Settings) Validate() error {
	var errs []error

	if _, err := parseEndpoint(s.Endpoint); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, s.validateListener()...)

	if s.CacheTTL <= 0 {
		errs = append(errs, errors.New("cache TTL must be greater than zero"))
	}
	if s.RequestTimeout <= 0 {
		errs = append(errs, errors.New("request timeout must be greater than zero"))
	}
	if s.ShutdownGracePeriod <= 0 {
		errs = append(errs, errors.New("shutdown grace period must be greater than zero"))
	}
	if s.PoolSize < 1 {
		errs = append(errs, errors.New("pool size must be at least 1"))
	}
	if s.MaxEntries < 1 {
		errs = append(errs, errors.New("cache size must be at least 1"))
	}

	if len(s.GrantTypes) == 0 {
		errs = append(errs, errors.New("at least one grant type must be allowed"))
	}
	if slices.Contains(s.GrantTypes, "") {
		errs = append(errs, errors.New("grant types cannot be blank"))
	}

	return errors.Join(errs...)
}

// validateListener checks the listen address and the TLS files together,
// since whether plain HTTP is acceptable depends on both.
func (s Settings) validateListener() []error {
	var errs []error

	if (s.TLSCertFile == "") != (s.TLSKeyFile == "") {
		errs = append(errs, errors.New("TLS needs both a certificate file and a key file"))
	}

	host, _, err := net.SplitHostPort(s.ListenAddr)
	switch {
	case s.ListenAddr == "":
		errs = append(errs, errors.New("no listen address provided"))
	case err != nil:
		errs = append(errs, fmt.Errorf("listen address %q is not host:port: %w", s.ListenAddr, err))
	case !s.tlsEnabled() && !s.AllowPlainHTTP && !isLoopback(host):
		errs = append(errs, fmt.Errorf(
			"refusing to serve plain HTTP on %q, which is not a loopback address: "+
				"configure a TLS certificate and key, or allow plain HTTP explicitly", s.ListenAddr))
	}

	return errs
}

func (s Settings) tlsEnabled() bool {
	return s.TLSCertFile != "" && s.TLSKeyFile != ""
}

// parseEndpoint checks the downstream base URL and returns it parsed.
func parseEndpoint(endpoint string) (*url.URL, error) {
	if endpoint == "" {
		return nil, errors.New("downstream endpoint cannot be blank")
	}

	u, err := url.Parse(endpoint)
	if err != nil {
		// The parse error repeats the URL, which could carry a password.
		return nil, errors.New("downstream endpoint is not a valid URL")
	}

	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("downstream endpoint must be an http or https URL")
	case u.Host == "":
		return nil, errors.New("downstream endpoint must name a host")
	case u.User != nil:
		return nil, errors.New("downstream endpoint must not contain credentials")
	case u.RawQuery != "" || u.Fragment != "":
		return nil, errors.New("downstream endpoint must not have a query or fragment")
	case u.RawPath != "":
		// The request path is appended to the decoded path, which would
		// lose an escape such as %2F.
		return nil, errors.New("downstream endpoint path must not contain escaped characters")
	}

	return u, nil
}

// isLoopback reports whether host can only be reached from this machine.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}
