// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxConfigSize caps the configuration file that will be read.
const maxConfigSize = 1 << 20

// configFile is a parsed configuration file: section name, then setting
// name, then value. Names are held in lower case.
type configFile map[string]map[string]configValue

// configValue is what the file gives a setting. A setting written with no
// value, or with YAML's null, is named but not set: it takes its value
// from elsewhere. One written as an empty string or an empty list is set,
// to nothing.
type configValue struct {
	text string
	set  bool
}

// configNames are the file names searched for when none is given.
func configNames() []string {
	return []string{"." + appName, "." + appName + ".yaml", "." + appName + ".yml"}
}

// findConfig returns the path of the configuration file to use, or blank
// if there is none. A file named on the command line must exist. Without
// one, the working directory and then the home directory are searched.
func findConfig(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("configuration file: %w", err)
		}

		return explicit, nil
	}

	dirs := []string{"."}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, home)
	}

	for _, dir := range dirs {
		for _, name := range configNames() {
			path := filepath.Join(dir, name)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path, nil
			}
		}
	}

	return "", nil
}

// loadConfig finds, reads and parses the configuration file. It returns
// the path that was read, which is blank when there is no file.
func loadConfig(explicit string) (configFile, string, error) {
	path, err := findConfig(explicit)
	if err != nil || path == "" {
		return nil, "", err
	}

	data, err := readLimited(path, maxConfigSize)
	if err != nil {
		return nil, "", fmt.Errorf("configuration file: %w", err)
	}

	config, err := parseConfig(data)
	if err != nil {
		return nil, "", fmt.Errorf("configuration file %s: %w", path, err)
	}

	return config, path, nil
}

// readLimited reads a regular file of at most limit bytes.
func readLimited(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	switch {
	case !info.Mode().IsRegular():
		return nil, &fs.PathError{Op: "read", Path: path, Err: errors.New("not a regular file")}
	case info.Size() > limit:
		return nil, &fs.PathError{Op: "read", Path: path, Err: errors.New("file is too large")}
	}

	return os.ReadFile(path) //nolint:gosec // G304: reading the file the user named is the purpose
}

// parseConfig parses a configuration file. The format is the small part
// of YAML the file needs: section headings, each followed by indented
// "name: value" lines.
//
//	# comment
//	serve:
//	  downstream: https://provider.example/tenant
//	  port: 8090
//	  grantTypes: [password, client_credentials]
//
// A value is plain text, text in single or double quotes, or a list in
// square brackets, which is read as its items joined by commas. Anything
// else that YAML allows is reported as an error and not guessed at.
func parseConfig(data []byte) (configFile, error) {
	config := configFile{}

	var (
		section map[string]configValue
		indent  int
	)

	text := strings.TrimPrefix(string(data), "\ufeff")

	number := 0
	for raw := range strings.SplitSeq(text, "\n") {
		number++

		line := strings.TrimRight(raw, " \t\r")
		body := strings.TrimLeft(line, " ")
		depth := len(line) - len(body)

		switch {
		case body == "" || body[0] == '#':
			continue
		case line == "---":
			continue
		case body[0] == '\t':
			return nil, lineError(number, "indent with spaces, not tabs")
		}

		name, value, err := splitSetting(body)
		if err != nil {
			return nil, lineError(number, "%s", err)
		}

		if depth == 0 {
			if value.set {
				return nil, lineError(number, "a setting must be indented beneath a section heading such as \"serve:\"")
			}
			if _, exists := config[name]; exists {
				return nil, lineError(number, "section %q appears twice", name)
			}

			section, indent = map[string]configValue{}, 0
			config[name] = section

			continue
		}

		switch {
		case section == nil:
			return nil, lineError(number, "a setting must be indented beneath a section heading such as \"serve:\"")
		case indent == 0:
			indent = depth
		case depth != indent:
			return nil, lineError(number, "settings in a section must share one indentation; nesting is not supported")
		}

		if _, exists := section[name]; exists {
			return nil, lineError(number, "setting %q appears twice", name)
		}

		section[name] = value
	}

	return config, nil
}

func lineError(number int, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", number, fmt.Sprintf(format, args...))
}

// splitSetting splits "name: value" into the name in lower case and the
// value with quotes and comments removed.
func splitSetting(body string) (name string, value configValue, err error) {
	if body == "-" || strings.HasPrefix(body, "- ") {
		return "", configValue{}, errors.New("a list must be written on one line, as [a, b]")
	}

	end := 0
	for end < len(body) && isNameByte(body[end]) {
		end++
	}

	rest := body[end:]

	switch {
	case end == 0, rest == "", rest[0] != ':':
		return "", configValue{}, errors.New("expected \"name: value\"")
	case len(rest) > 1 && rest[1] != ' ':
		return "", configValue{}, errors.New("expected a space after the colon")
	}

	value, err = parseValue(strings.TrimLeft(rest[1:], " "))
	if err != nil {
		return "", configValue{}, err
	}

	return strings.ToLower(body[:end]), value, nil
}

func isNameByte(c byte) bool {
	return c == '_' || c == '-' || c == '.' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// parseValue reads the value part of a setting.
func parseValue(text string) (configValue, error) {
	if text == "" || text[0] == '#' {
		return configValue{}, nil
	}

	switch text[0] {
	case '"', '\'':
		value, rest, err := parseQuoted(text)
		if err != nil {
			return configValue{}, err
		}
		if rest = strings.TrimLeft(rest, " \t"); rest != "" && rest[0] != '#' {
			return configValue{}, errors.New("unexpected text after the closing quote")
		}

		return configValue{text: value, set: true}, nil
	case '[':
		value, err := parseList(stripComment(text))
		if err != nil {
			return configValue{}, err
		}

		return configValue{text: value, set: true}, nil
	case '{', '|', '>', '&', '*', '!', '%', '@', '`', ',', ']', '}':
		return configValue{}, fmt.Errorf("unsupported value starting with %q: put text that starts this way in quotes", text[0])
	}

	switch value := stripComment(text); value {
	case "~", "null", "Null", "NULL":
		return configValue{}, nil // the ways YAML writes "no value"
	default:
		return configValue{text: value, set: true}, nil
	}
}

// stripComment removes a trailing comment, which starts at a # that
// follows a space or a tab.
func stripComment(text string) string {
	for i := 1; i < len(text); i++ {
		if text[i] == '#' && (text[i-1] == ' ' || text[i-1] == '\t') {
			text = text[:i]

			break
		}
	}

	return strings.TrimRight(text, " \t")
}

// parseQuoted reads a quoted string from the start of text and returns it
// with what follows the closing quote.
func parseQuoted(text string) (value, rest string, err error) {
	quote := text[0]

	if quote == '\'' {
		// In single quotes the only escape is a doubled quote.
		var b strings.Builder

		for i := 1; i < len(text); i++ {
			if text[i] != '\'' {
				b.WriteByte(text[i])

				continue
			}

			if i+1 < len(text) && text[i+1] == '\'' {
				b.WriteByte('\'')
				i++

				continue
			}

			return b.String(), text[i+1:], nil
		}

		return "", "", errors.New("missing closing quote")
	}

	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			value, err := strconv.Unquote(text[:i+1])
			if err != nil {
				return "", "", errors.New("invalid text in double quotes")
			}

			return value, text[i+1:], nil
		}
	}

	return "", "", errors.New("missing closing quote")
}

// parseList reads "[a, b]" and returns its items joined by commas.
func parseList(text string) (string, error) {
	if !strings.HasSuffix(text, "]") {
		return "", errors.New("a list must open and close on one line, as [a, b]")
	}

	inner := strings.TrimSpace(text[1 : len(text)-1])
	if inner == "" {
		return "", nil
	}

	var items []string

	for item := range strings.SplitSeq(inner, ",") {
		item = strings.TrimSpace(item)

		if item != "" && (item[0] == '"' || item[0] == '\'') {
			value, rest, err := parseQuoted(item)
			if err != nil || rest != "" {
				return "", errors.New("invalid quoted item in list")
			}

			item = value
		}

		if item == "" || strings.ContainsAny(item, "[]{}") {
			return "", errors.New("a list holds plain items, as [a, b]")
		}

		items = append(items, item)
	}

	return strings.Join(items, ","), nil
}
