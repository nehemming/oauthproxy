// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nehemming/oauthproxy/internal/proxy"
)

const (
	// envPrefix starts the name of every environment variable read.
	envPrefix = "OAP"

	// serveSection is the configuration file section for the serve command.
	serveSection = "serve"
)

// Names of the serve settings, as written in the configuration file.
const (
	keyDownstream     = "downstream"
	keyAddress        = "address"
	keyPort           = "port"
	keyCacheTTL       = "cacheTTL"
	keyTimeout        = "timeout"
	keyShutdown       = "shutdown"
	keyPoolSize       = "poolSize"
	keyGrantTypes     = "grantTypes"
	keyTLSCert        = "tlsCert"
	keyTLSKey         = "tlsKey"
	keyAllowPlainHTTP = "allowPlainHTTP"
	keySilent         = "silent"
)

// setting describes one serve setting and the three places it is read
// from: a flag, an environment variable and the configuration file.
type setting struct {
	key      string
	flag     string
	fallback string
	boolean  bool
	usage    string
}

// env returns the name of the setting's environment variable.
func (s setting) env() string {
	return envPrefix + "_" + strings.ToUpper(serveSection+"_"+s.key)
}

// serveSettings lists the settings of the serve command.
func serveSettings() []setting {
	host, port, _ := net.SplitHostPort(proxy.DefaultListenAddr)
	grants := strings.Join(proxy.DefaultSettings().GrantTypes, ",")

	return []setting{
		{key: keyDownstream, flag: "downstream", usage: "base URL of the downstream token provider (required)"},
		{key: keyAddress, flag: "address", fallback: host, usage: "address to listen on"},
		{key: keyPort, flag: "port", fallback: port, usage: "port to listen on"},
		{
			key: keyCacheTTL, flag: "cache-ttl", fallback: minutes(proxy.DefaultCacheTTL),
			usage: "longest time a response is cached: minutes, or a duration such as 90s",
		},
		{
			key: keyTimeout, flag: "timeout", fallback: seconds(proxy.DefaultRequestTimeout),
			usage: "time allowed for the downstream provider to answer: seconds, or a duration",
		},
		{
			key: keyShutdown, flag: "shutdown", fallback: seconds(proxy.DefaultShutdownGracePeriod),
			usage: "time allowed for requests to finish on shutdown: seconds, or a duration",
		},
		{
			key: keyPoolSize, flag: "pool-size", fallback: strconv.Itoa(proxy.DefaultPoolSize),
			usage: "number of downstream requests allowed at once",
		},
		{key: keyGrantTypes, flag: "grant-types", fallback: grants, usage: "grant types accepted, separated by commas"},
		{key: keyTLSCert, flag: "tls-cert", usage: "PEM certificate file; with --tls-key, serve HTTPS instead of HTTP"},
		{key: keyTLSKey, flag: "tls-key", usage: "PEM private key file for --tls-cert"},
		{
			key: keyAllowPlainHTTP, flag: "allow-plain-http", fallback: "false", boolean: true,
			usage: "allow HTTP without TLS on an address that is not a loopback address",
		},
		{key: keySilent, flag: "silent", fallback: "false", boolean: true, usage: "write no log output"},
	}
}

func minutes(d time.Duration) string { return strconv.FormatInt(int64(d/time.Minute), 10) }
func seconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }

// flagValue is a flag that remembers whether it was given.
type flagValue struct {
	value   string
	set     bool
	boolean bool
}

func (f *flagValue) String() string { return f.value }

func (f *flagValue) Set(value string) error {
	f.value, f.set = value, true

	return nil
}

// IsBoolFlag lets a boolean flag be given without a value.
func (f *flagValue) IsBoolFlag() bool { return f.boolean }

// source says where a value came from, for error messages.
type source struct {
	value string
	from  string
}

// serve runs the proxy server until ctx is cancelled.
func (a *app) serve(ctx context.Context, args []string) error {
	settings := serveSettings()
	given := make(map[string]*flagValue, len(settings))

	flags := a.newFlagSet("serve", func(w io.Writer) { serveUsage(w, settings) })
	for _, s := range settings {
		given[s.key] = &flagValue{boolean: s.boolean}
		flags.Var(given[s.key], s.flag, s.usage)
	}

	if err := a.parse(flags, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return usagef("serve takes no arguments, but got %q", flags.Arg(0))
	}

	config, configPath, err := loadConfig(a.configFile)
	if err != nil {
		return err
	}

	values, err := resolve(settings, given, os.LookupEnv, config)
	if err != nil {
		return err
	}

	proxySettings, silent, err := buildSettings(values)
	if err != nil {
		return err
	}

	if !silent {
		proxySettings.Logger = slog.New(slog.NewTextHandler(a.stderr, nil))
		if configPath != "" {
			proxySettings.Logger.InfoContext(ctx, "using configuration file", "path", configPath)
		}
	}

	return proxy.Run(ctx, proxySettings)
}

// serveUsage prints the help for the serve command.
func serveUsage(w io.Writer, settings []setting) {
	var b strings.Builder

	b.WriteString("Run the proxy server.\n\nUsage:\n\n  oauthproxy serve [flags]\n\n")
	b.WriteString("Each setting is read from its flag, then its environment variable, then the\n")
	b.WriteString("\"serve\" section of the configuration file, and otherwise takes its default.\n\nFlags:\n\n")

	for _, s := range settings {
		fmt.Fprintf(&b, "  --%s\n      %s\n      environment %s, configuration %s", s.flag, s.usage, s.env(), s.key)
		if s.fallback != "" {
			fmt.Fprintf(&b, ", default %s", s.fallback)
		}
		b.WriteString("\n")
	}

	b.WriteString("  --" + flagConfig + "\n      configuration file to read\n")

	_, _ = io.WriteString(w, b.String())
}

// resolve finds the value of every setting: the flag if given, else the
// environment variable if set, else the configuration file, else the
// default. A name in the file that is not a setting is an error, so that a
// misspelling is not silently ignored.
func resolve(
	settings []setting,
	given map[string]*flagValue,
	lookupEnv func(string) (string, bool),
	config configFile,
) (map[string]source, error) {
	known := make([]string, 0, len(settings))
	for _, s := range settings {
		known = append(known, strings.ToLower(s.key))
	}

	for section, entries := range config {
		if section != serveSection {
			return nil, fmt.Errorf("configuration file: unknown section %q", section)
		}

		for name := range entries {
			if !slices.Contains(known, name) {
				return nil, fmt.Errorf("configuration file: unknown setting %q in section %q", name, section)
			}
		}
	}

	values := make(map[string]source, len(settings))

	for _, s := range settings {
		values[s.key] = source{value: s.fallback, from: "the default"}

		// A setting the file sets to nothing, such as an empty list, is
		// still set: it is not replaced by the default.
		if value := config[serveSection][strings.ToLower(s.key)]; value.set {
			values[s.key] = source{value: value.text, from: "the configuration file"}
		}
		if value, ok := lookupEnv(s.env()); ok && value != "" {
			values[s.key] = source{value: value, from: s.env()}
		}
		if f := given[s.key]; f != nil && f.set {
			values[s.key] = source{value: f.value, from: "--" + s.flag}
		}
	}

	return values, nil
}

// buildSettings converts the resolved values into proxy settings. Every
// value that cannot be read is reported, not only the first.
func buildSettings(values map[string]source) (settings proxy.Settings, silent bool, err error) {
	var errs []error

	note := func(key string, err error) {
		if err != nil {
			v := values[key]
			errs = append(errs, fmt.Errorf("invalid %s %q from %s: %w", key, v.value, v.from, err))
		}
	}

	settings = proxy.DefaultSettings()
	settings.Endpoint = values[keyDownstream].value
	settings.TLSCertFile = values[keyTLSCert].value
	settings.TLSKeyFile = values[keyTLSKey].value
	settings.GrantTypes = splitList(values[keyGrantTypes].value)

	port, err := strconv.ParseUint(values[keyPort].value, 10, 16)
	if err == nil && port == 0 {
		err = errors.New("must be between 1 and 65535")
	}
	note(keyPort, unwrapNumError(err))
	settings.ListenAddr = net.JoinHostPort(values[keyAddress].value, strconv.FormatUint(port, 10))

	settings.CacheTTL, err = parseDuration(values[keyCacheTTL].value, time.Minute)
	note(keyCacheTTL, err)
	settings.RequestTimeout, err = parseDuration(values[keyTimeout].value, time.Second)
	note(keyTimeout, err)
	settings.ShutdownGracePeriod, err = parseDuration(values[keyShutdown].value, time.Second)
	note(keyShutdown, err)

	settings.PoolSize, err = strconv.Atoi(values[keyPoolSize].value)
	note(keyPoolSize, unwrapNumError(err))

	settings.AllowPlainHTTP, err = parseBool(values[keyAllowPlainHTTP].value)
	note(keyAllowPlainHTTP, err)
	silent, err = parseBool(values[keySilent].value)
	note(keySilent, err)

	if len(errs) > 0 {
		return proxy.Settings{}, false, errors.Join(errs...)
	}

	return settings, silent, nil
}

// parseDuration reads a duration. A whole number is a count of unit, which
// is how these settings were first defined; anything else is a duration in
// Go's notation, such as 90s or 1h30m.
func parseDuration(text string, unit time.Duration) (time.Duration, error) {
	if count, err := strconv.ParseInt(text, 10, 64); err == nil {
		if count < 0 || count > int64(maxDuration/unit) {
			return 0, errors.New("out of range")
		}

		return time.Duration(count) * unit, nil
	}

	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, errors.New("not a whole number or a duration such as 90s")
	}

	return d, nil
}

const maxDuration = time.Duration(1<<63 - 1)

// parseBool reads a boolean, accepting the words YAML does as well as the
// forms the flag package does.
func parseBool(text string) (bool, error) {
	switch strings.ToLower(text) {
	case "yes", "on":
		return true, nil
	case "no", "off":
		return false, nil
	}

	value, err := strconv.ParseBool(text)
	if err != nil {
		return false, errors.New("not true or false")
	}

	return value, nil
}

// splitList splits text on commas and spaces and drops empty items.
func splitList(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
}

// unwrapNumError returns the reason inside a strconv error, without the
// function name and the input that strconv puts around it.
func unwrapNumError(err error) error {
	if numErr, ok := errors.AsType[*strconv.NumError](err); ok {
		return numErr.Err
	}

	return err
}

var _ flag.Value = (*flagValue)(nil)
