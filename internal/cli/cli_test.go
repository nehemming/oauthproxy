// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"help command", []string{"help"}, ExitOK, "Usage:", ""},
		{"help flag", []string{"--help"}, ExitOK, "Usage:", ""},
		{"short help flag", []string{"-h"}, ExitOK, "Usage:", ""},
		{"version command", []string{"version"}, ExitOK, "oauthproxy 1.2.3\n", ""},
		{"version flag", []string{"--version"}, ExitOK, "oauthproxy 1.2.3\n", ""},
		{"single dash", []string{"-version"}, ExitOK, "oauthproxy 1.2.3\n", ""},
		{"no command", nil, ExitUsage, "", "no command given"},
		{"unknown command", []string{"start"}, ExitUsage, "", `unknown command "start"`},
		{"unknown flag", []string{"--nope"}, ExitUsage, "", "flag provided but not defined"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), tt.args, &stdout, &stderr, "1.2.3")

			if code != tt.code {
				t.Errorf("exit code = %d, want %d", code, tt.code)
			}
			if !strings.Contains(stdout.String(), tt.stdout) || (tt.stdout == "" && stdout.Len() != 0) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.stdout)
			}
			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.stderr)
			}
		})
	}
}

// failingWriter refuses everything written to it.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

func TestRunReportsAFailedWrite(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"version", "help"} {
		var stderr bytes.Buffer

		if code := Run(t.Context(), []string{command}, failingWriter{}, &stderr, "1.2.3"); code != ExitError {
			t.Errorf("%s: exit code = %d, want %d", command, code, ExitError)
		}
		if !strings.Contains(stderr.String(), "closed pipe") {
			t.Errorf("%s: stderr = %q", command, stderr.String())
		}
	}
}
