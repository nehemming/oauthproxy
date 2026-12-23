// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Limits on what the server will read from a client.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
)

// Run listens on the address in settings and serves the proxy until ctx is
// cancelled, then shuts down gracefully. It returns an error if the
// settings are invalid, the service cannot start, or it fails while
// running.
func Run(ctx context.Context, settings Settings) error {
	if err := settings.Validate(); err != nil {
		return err
	}

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp", settings.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", settings.ListenAddr, err)
	}

	return Serve(ctx, listener, settings)
}

// Serve serves the proxy on listener until ctx is cancelled, then shuts
// down gracefully. It always closes the listener. With a TLS certificate
// in the settings it serves HTTPS, and otherwise HTTP.
func Serve(ctx context.Context, listener net.Listener, settings Settings) error {
	server, handler, err := newServer(settings)
	if err != nil {
		_ = listener.Close()

		return err
	}
	defer handler.Close()

	scheme := "http"
	if server.TLSConfig != nil {
		scheme = "https"
	}

	handler.log.InfoContext(ctx, "listening",
		"address", scheme+"://"+listener.Addr().String(), "downstream", handler.endpoint.Redacted())

	failed := make(chan error, 1)

	go func() {
		if server.TLSConfig != nil {
			failed <- server.ServeTLS(listener, "", "")
		} else {
			failed <- server.Serve(listener)
		}
	}()

	select {
	case err := <-failed:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	handler.log.InfoContext(ctx, "shutting down")

	// The grace period starts now, so it cannot inherit the cancellation
	// that began the shutdown.
	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), settings.ShutdownGracePeriod)
	defer cancel()

	if err := server.Shutdown(grace); err != nil {
		// Requests still running are cut off: closing the handler ends
		// their downstream calls, and closing the server their connections.
		handler.Close()
		_ = server.Close()

		return fmt.Errorf("shutdown: %w", err)
	}

	handler.log.InfoContext(ctx, "shutdown complete")

	return nil
}

// newServer builds the HTTP server and the proxy it serves.
func newServer(settings Settings) (*http.Server, *Proxy, error) {
	var tlsConfig *tls.Config

	if settings.tlsEnabled() {
		certificate, err := tls.LoadX509KeyPair(settings.TLSCertFile, settings.TLSKeyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("load TLS certificate: %w", err)
		}

		tlsConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certificate},
		}
	}

	handler, err := New(settings)
	if err != nil {
		return nil, nil, err
	}

	server := &http.Server{
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(handler.log.Handler(), slog.LevelWarn),
	}

	return server, handler, nil
}
