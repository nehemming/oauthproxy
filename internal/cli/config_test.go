// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unset stands, in the tests, for a setting the file names without giving
// it a value.
const unset = "<unset>"

func TestParseConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want map[string]string // the serve section
	}{
		{"empty", "", nil},
		{"comments only", "# nothing\n\n   # here\n", nil},
		{"empty section", "serve:\n", map[string]string{}},
		{
			"plain values",
			"serve:\n  downstream: https://provider.example/tenant\n  port: 8090\n  silent: true\n",
			map[string]string{"downstream": "https://provider.example/tenant", "port": "8090", "silent": "true"},
		},
		{
			"names are folded to lower case",
			"Serve:\n  cacheTTL: 15\n  PoolSize: 4\n",
			map[string]string{"cachettl": "15", "poolsize": "4"},
		},
		{
			"comments, blank lines and document marker",
			"---\n# top\nserve: # the server\n\n  port: 9000 # the port\n  # between\n  timeout: 5\n",
			map[string]string{"port": "9000", "timeout": "5"},
		},
		{
			"a hash without a space before it is part of the value",
			"serve:\n  downstream: https://provider.example/a#b\n",
			map[string]string{"downstream": "https://provider.example/a#b"},
		},
		{
			"quoted values",
			"serve:\n  downstream: \"https://provider.example/a #b\"\n  tlsCert: 'it''s here.pem' # note\n  tlsKey: \"tab\\there\"\n",
			map[string]string{"downstream": "https://provider.example/a #b", "tlscert": "it's here.pem", "tlskey": "tab\there"},
		},
		{
			"lists",
			"serve:\n  grantTypes: [password, \"client_credentials\", 'refresh_token'] # all\n  address: []\n",
			map[string]string{"granttypes": "password,client_credentials,refresh_token", "address": ""},
		},
		{
			"a comment may follow a tab",
			"serve:\n  port: 9000\t# the port\n",
			map[string]string{"port": "9000"},
		},
		{
			"the ways of writing no value",
			"serve:\n  tlsCert: ~\n  tlsKey: null # none\n  address: \"null\"\n",
			map[string]string{"tlscert": unset, "tlskey": unset, "address": "null"},
		},
		{"empty value", "serve:\n  tlsCert:\n  tlsKey: # none\n", map[string]string{"tlscert": unset, "tlskey": unset}},
		{
			"an empty string or list is a value, which no value is not",
			"serve:\n  grantTypes: []\n  address: \"\"\n  tlsCert: ''\n  tlsKey:\n",
			map[string]string{"granttypes": "", "address": "", "tlscert": "", "tlskey": unset},
		},
		{"deeper indentation", "serve:\n      port: 1\n      timeout: 2\n", map[string]string{"port": "1", "timeout": "2"}},
		{"windows line endings and BOM", "\ufeffserve:\r\n  port: 1\r\n", map[string]string{"port": "1"}},
		{"trailing spaces", "serve:   \n  port: 1   \n", map[string]string{"port": "1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config, err := parseConfig([]byte(tt.text))
			if err != nil {
				t.Fatalf("parseConfig: %v", err)
			}

			section, present := config[serveSection]

			var got map[string]string
			if present {
				got = make(map[string]string, len(section))
			}

			for name, value := range section {
				got[name] = unset
				if value.set {
					got[name] = value.text
				}
			}

			if present != (tt.want != nil) || !maps.Equal(got, tt.want) {
				t.Errorf("serve section = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseConfigErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want string
	}{
		{"setting outside a section", "port: 8090\n", "line 1: a setting must be indented beneath a section"},
		{"indented before any section", "  port: 8090\n", "line 1: a setting must be indented beneath a section"},
		{"tab indentation", "serve:\n\tport: 8090\n", "line 2: indent with spaces"},
		{"uneven indentation", "serve:\n  port: 1\n    timeout: 2\n", "line 3: settings in a section must share one indentation"},
		{"duplicate setting", "serve:\n  port: 1\n  Port: 2\n", `line 3: setting "port" appears twice`},
		{"duplicate section", "serve:\nServe:\n", `line 2: section "serve" appears twice`},
		{"no colon", "serve:\n  port 8090\n", `line 2: expected "name: value"`},
		{"no name", "serve:\n  : 8090\n", `line 2: expected "name: value"`},
		{"no space after colon", "serve:\n  port:8090\n", "line 2: expected a space after the colon"},
		{"block list", "serve:\n  grantTypes:\n  - password\n", "line 3: a list must be written on one line"},
		{"unclosed list", "serve:\n  grantTypes: [password,\n", "line 2: a list must open and close on one line"},
		{"nested list", "serve:\n  grantTypes: [[a], b]\n", "line 2: a list holds plain items"},
		{"empty list item", "serve:\n  grantTypes: [a,,b]\n", "line 2: a list holds plain items"},
		{"bad quoted list item", "serve:\n  grantTypes: ['a, b]\n", "line 2: invalid quoted item"},
		{"mapping value", "serve:\n  port: {a: 1}\n", "line 2: unsupported value"},
		{"block scalar", "serve:\n  port: |\n", "line 2: unsupported value"},
		{"anchor", "serve:\n  port: &p 1\n", "line 2: unsupported value"},
		{"unclosed double quote", "serve:\n  tlsCert: \"abc\n", "line 2: missing closing quote"},
		{"unclosed single quote", "serve:\n  tlsCert: 'abc\n", "line 2: missing closing quote"},
		{"bad escape", "serve:\n  tlsCert: \"a\\qb\"\n", "line 2: invalid text in double quotes"},
		{"text after quote", "serve:\n  tlsCert: \"a\" b\n", "line 2: unexpected text after the closing quote"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseConfig([]byte(tt.text))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

// isolate gives the test an empty working directory and home directory, so
// that no configuration file on the machine is found.
func isolate(t *testing.T) (workDir, homeDir string) {
	t.Helper()

	workDir, homeDir = t.TempDir(), t.TempDir()

	t.Chdir(workDir)
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	return workDir, homeDir
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFindConfig(t *testing.T) {
	workDir, homeDir := isolate(t)

	if path, err := findConfig(""); err != nil || path != "" {
		t.Fatalf("findConfig with no files = %q, %v", path, err)
	}

	writeFile(t, filepath.Join(homeDir, ".oauthproxy.yml"), "serve:\n")

	if path, err := findConfig(""); err != nil || path != filepath.Join(homeDir, ".oauthproxy.yml") {
		t.Fatalf("findConfig = %q, %v; want the file in the home directory", path, err)
	}

	writeFile(t, filepath.Join(workDir, ".oauthproxy"), "serve:\n")

	if path, err := findConfig(""); err != nil || path != ".oauthproxy" {
		t.Fatalf("findConfig = %q, %v; want the file in the working directory", path, err)
	}

	explicit := filepath.Join(workDir, "custom.yaml")
	writeFile(t, explicit, "serve:\n")

	if path, err := findConfig(explicit); err != nil || path != explicit {
		t.Fatalf("findConfig(explicit) = %q, %v", path, err)
	}

	if _, err := findConfig(filepath.Join(workDir, "missing.yaml")); err == nil {
		t.Error("a named file that does not exist was accepted")
	}
}

func TestFindConfigIgnoresDirectories(t *testing.T) {
	workDir, _ := isolate(t)

	if err := os.Mkdir(filepath.Join(workDir, ".oauthproxy"), 0o700); err != nil {
		t.Fatal(err)
	}

	if path, err := findConfig(""); err != nil || path != "" {
		t.Errorf("findConfig = %q, %v; want nothing", path, err)
	}
}

func TestLoadConfig(t *testing.T) {
	workDir, _ := isolate(t)

	if config, path, err := loadConfig(""); err != nil || path != "" || config != nil {
		t.Fatalf("loadConfig with no file = %v, %q, %v", config, path, err)
	}

	good := filepath.Join(workDir, "good.yaml")
	writeFile(t, good, "serve:\n  port: 9001\n")

	config, path, err := loadConfig(good)
	if err != nil || path != good || config[serveSection]["port"].text != "9001" {
		t.Fatalf("loadConfig = %v, %q, %v", config, path, err)
	}

	bad := filepath.Join(workDir, "bad.yaml")
	writeFile(t, bad, "serve:\n  port 9001\n")

	if _, _, err := loadConfig(bad); err == nil || !strings.Contains(err.Error(), "bad.yaml: line 2") {
		t.Errorf("loadConfig(bad) = %v, want the file and line", err)
	}

	if _, _, err := loadConfig(workDir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("loadConfig(directory) = %v", err)
	}

	huge := filepath.Join(workDir, "huge.yaml")
	writeFile(t, huge, strings.Repeat("#", maxConfigSize+1))

	if _, _, err := loadConfig(huge); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("loadConfig(huge) = %v", err)
	}
}

// FuzzParseConfig checks that no file can make the parser panic, and that
// what it accepts is always well formed.
func FuzzParseConfig(f *testing.F) {
	for _, seed := range []string{
		"serve:\n  downstream: https://provider.example\n  port: 8090\n",
		"serve:\n  grantTypes: [password, 'a', \"b\"] # c\n",
		"serve:\n  a: \"x\\\"y\" # z\n  b: 'it''s'\n",
		"a:\n b: [\n", "a:\n b: \"\\", "a:\n b: '", "\t", "- x", ":", "a: b", "\ufeff---\n",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, text string) {
		config, err := parseConfig([]byte(text))
		if err != nil {
			if config != nil {
				t.Fatal("a config was returned with an error")
			}

			return
		}

		for section, entries := range config {
			if section == "" || section != strings.ToLower(section) {
				t.Fatalf("section name %q", section)
			}

			for name := range entries {
				if name == "" || name != strings.ToLower(name) || strings.ContainsAny(name, " :#\n") {
					t.Fatalf("setting name %q", name)
				}
			}
		}
	})
}
