// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

// Package cli is the command line interface to oauthproxy.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
)

// Process exit codes returned by Run.
const (
	// ExitOK indicates success.
	ExitOK = 0

	// ExitError indicates the command ran and failed.
	ExitError = 1

	// ExitUsage indicates the command line could not be understood.
	ExitUsage = 2
)

const (
	appName    = "oauthproxy"
	flagConfig = "config"
)

const usageText = `oauthproxy is a caching proxy for OAuth 2.0 token requests.

Usage:

  oauthproxy [--config file] <command> [flags]

Commands:

  serve      run the proxy server
  request    send one token request, to check a set of credentials
  version    print the version
  help       print this help

Run "oauthproxy <command> --help" for the flags of a command.
`

// usageError is a mistake in the command line, as opposed to a failure of
// the command itself.
type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

func usagef(format string, args ...any) error {
	return &usageError{message: fmt.Sprintf(format, args...)}
}

// app holds what the commands share.
type app struct {
	stdout     io.Writer
	stderr     io.Writer
	version    string
	configFile string

	// usage prints the help of the command whose flags are being parsed.
	usage func(io.Writer)
}

// Run executes the command line in args, which excludes the program name,
// and returns the process exit code. Cancelling ctx stops a running
// command. Output goes to stdout, and logs and errors to stderr.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, version string) int {
	a := &app{stdout: stdout, stderr: stderr, version: version}

	err := a.run(ctx, args)

	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, flag.ErrHelp):
		return ExitOK
	}

	fmt.Fprintf(stderr, "%s: %v\n", appName, err) //nolint:errcheck // nowhere to report a failed write to stderr

	if _, ok := errors.AsType[*usageError](err); ok {
		return ExitUsage
	}

	return ExitError
}

func (a *app) run(ctx context.Context, args []string) error {
	flags := a.newFlagSet(appName, func(w io.Writer) { _, _ = io.WriteString(w, usageText) })
	showVersion := flags.Bool("version", false, "print the version")

	if err := a.parse(flags, args); err != nil {
		return err
	}

	if *showVersion {
		return a.printVersion()
	}

	if flags.NArg() == 0 {
		return usagef("no command given: run %q for the list", appName+" help")
	}

	command, rest := flags.Arg(0), flags.Args()[1:]

	switch command {
	case "serve":
		return a.serve(ctx, rest)
	case "request":
		return a.request(ctx, rest)
	case "version":
		return a.printVersion()
	case "help":
		_, err := io.WriteString(a.stdout, usageText)

		return err
	default:
		return usagef("unknown command %q: run %q for the list", command, appName+" help")
	}
}

func (a *app) printVersion() error {
	_, err := fmt.Fprintf(a.stdout, "%s %s\n", appName, a.version)

	return err
}

// newFlagSet returns a flag set that reports its errors to the caller and
// prints help, when asked for it, with usage. Every command accepts
// --config.
func (a *app) newFlagSet(name string, usage func(io.Writer)) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// The flag package calls Usage for a mistake as well as for --help.
	// Help is printed by parse, and a mistake gets the error alone.
	flags.Usage = func() {}
	flags.StringVar(&a.configFile, flagConfig, a.configFile,
		"configuration file (default: .oauthproxy in the working directory, then in the home directory)")

	a.usage = usage

	return flags
}

// parse parses args, turning a parse failure into a usage error. A request
// for help prints the help and is returned as flag.ErrHelp.
func (a *app) parse(flags *flag.FlagSet, args []string) error {
	err := flags.Parse(args)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		a.usage(a.stdout)

		return err
	default:
		return usagef("%v", err)
	}
}
