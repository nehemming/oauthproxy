// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

// Command oauthproxy is a caching proxy for OAuth 2.0 token requests.
//
// Test suites that log in to a real identity provider on every test soon
// meet its rate limit. Pointed at oauthproxy instead, they get the token
// the provider issued the first time, until that token is close to
// expiring. The provider is called once for each distinct set of
// credentials, however many tests ask.
//
// Run "oauthproxy help" for the commands, and see the README for the
// configuration.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/nehemming/oauthproxy/internal/cli"
)

// Set at release time with -ldflags "-X main.version=...". A binary built
// any other way reports what the Go toolchain recorded.
var (
	version string
	commit  string
	date    string
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The first signal starts a graceful shutdown. Handing signals back
	// to the system then lets a second one end the process at once.
	go func() {
		<-ctx.Done()
		stop()
	}()

	info, _ := debug.ReadBuildInfo()

	return cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, describe(version, commit, date, info))
}

// describe returns the version text: the version, then in brackets the
// commit and build date where they are known. Values missing from the
// release flags are taken from the build information.
func describe(version, commit, date string, info *debug.BuildInfo) string {
	if info != nil {
		if version == "" {
			version = info.Main.Version
		}

		for _, s := range info.Settings {
			switch {
			case s.Key == "vcs.revision" && commit == "":
				commit = s.Value
			case s.Key == "vcs.time" && date == "":
				date = s.Value
			}
		}
	}

	if version == "" || version == "(devel)" {
		version = "dev"
	}

	var details []string
	if commit != "" {
		details = append(details, "commit "+commit[:min(len(commit), 12)])
	}
	if date != "" {
		details = append(details, "built "+date)
	}

	if len(details) == 0 {
		return version
	}

	return version + " (" + strings.Join(details, ", ") + ")"
}
