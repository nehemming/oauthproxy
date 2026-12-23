// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"runtime/debug"
	"testing"
)

func TestDescribe(t *testing.T) {
	t.Parallel()

	built := &debug.BuildInfo{
		Main: debug.Module{Version: "v1.4.0"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"},
			{Key: "vcs.time", Value: "2026-12-01T10:00:00Z"},
			{Key: "vcs.modified", Value: "false"},
		},
	}

	tests := []struct {
		name                  string
		version, commit, date string
		info                  *debug.BuildInfo
		want                  string
	}{
		{"nothing known", "", "", "", nil, "dev"},
		{"development build", "", "", "", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
		{"release flags only", "1.2.3", "", "", nil, "1.2.3"},
		{"release flags", "1.2.3", "abcdef0", "2026-12-22", nil, "1.2.3 (commit abcdef0, built 2026-12-22)"},
		{"commit only", "1.2.3", "abcdef0", "", nil, "1.2.3 (commit abcdef0)"},
		{"date only", "1.2.3", "", "2026-12-22", nil, "1.2.3 (built 2026-12-22)"},
		{"go install", "", "", "", built, "v1.4.0 (commit 0123456789ab, built 2026-12-01T10:00:00Z)"},
		{"release flags win", "1.2.3", "abcdef0", "2026-12-22", built, "1.2.3 (commit abcdef0, built 2026-12-22)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := describe(tt.version, tt.commit, tt.date, tt.info); got != tt.want {
				t.Errorf("describe = %q, want %q", got, tt.want)
			}
		})
	}
}
