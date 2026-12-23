// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	// maxSecretsSize caps the credentials file that will be read.
	maxSecretsSize = 1 << 20

	// maxTokenResponse caps the response that will be printed.
	maxTokenResponse = 1 << 20

	defaultRequestTimeout = 30 * time.Second
)

// How the client ID and secret are sent with a token request.
const (
	authHeader = "header"
	authBody   = "body"
)

const requestUsage = `Request a token with the password grant, to check a set of credentials.

Usage:

  oauthproxy request [flags] <credentials-file>

The credentials file is JSON:

  {
    "api": {
      "tokenUrl": "http://localhost:8090/token",
      "username": "<username>",
      "password": "<password>",
      "clientId": "<client id>",
      "clientSecret": "<client secret>",
      "scopes": ["openid"],
      "authStyle": "header"
    }
  }

authStyle says where the client ID and secret are sent: "header" or "body".
Leave it out to try the header and then, if that is refused, the body.

The response body is written to standard output. The command fails if the
response is not a success.

Flags:

  --timeout duration
      time allowed for the request (default 30s)
`

// secretsFile is the credentials file read by the request command.
type secretsFile struct {
	API credentials `json:"api"`
}

// credentials are the details of one password grant.
type credentials struct {
	TokenURL     string   `json:"tokenUrl"`
	Username     string   `json:"username"`
	Password     string   `json:"password"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	Scopes       []string `json:"scopes"`
	AuthStyle    string   `json:"authStyle"`
}

// request sends one token request and prints the response.
func (a *app) request(ctx context.Context, args []string) error {
	flags := a.newFlagSet("request", func(w io.Writer) { _, _ = io.WriteString(w, requestUsage) })
	timeout := flags.Duration("timeout", defaultRequestTimeout, "time allowed for the request")

	if err := a.parse(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return usagef("request takes one argument, the credentials file")
	}
	if *timeout <= 0 {
		return usagef("timeout must be greater than zero")
	}

	creds, err := a.loadCredentials(flags.Arg(0))
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	client := &http.Client{
		// A redirect would send the credentials somewhere the file does
		// not name, so it is reported and not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	status, body, err := requestToken(ctx, client, creds)
	if err != nil {
		return err
	}

	if !bytes.HasSuffix(body, []byte("\n")) {
		body = append(body, '\n')
	}
	if _, err := a.stdout.Write(body); err != nil {
		return err
	}

	if status < 200 || status > 299 {
		return fmt.Errorf("token request failed: %d %s", status, http.StatusText(status))
	}

	return nil
}

// loadCredentials reads and checks the credentials file.
func (a *app) loadCredentials(path string) (*credentials, error) {
	if info, err := os.Stat(path); err == nil && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(a.stderr, "%s: warning: %s can be read by other users; consider chmod 600\n", appName, path) //nolint:errcheck // nowhere to report a failed write to stderr
	}

	data, err := readLimited(path, maxSecretsSize)
	if err != nil {
		return nil, fmt.Errorf("credentials file: %w", err)
	}

	var file secretsFile
	if jsonErr := json.Unmarshal(data, &file); jsonErr != nil {
		// The decoder's message can quote the file, which holds secrets.
		return nil, fmt.Errorf("credentials file %s is not valid JSON in the expected shape", path)
	}

	creds := &file.API

	u, err := url.Parse(creds.TokenURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("credentials file %s: tokenUrl must be an http or https URL", path)
	}

	switch creds.AuthStyle {
	case "", authHeader, authBody:
	default:
		return nil, fmt.Errorf("credentials file %s: authStyle must be %q or %q", path, authHeader, authBody)
	}

	return creds, nil
}

// requestToken sends the password grant and returns the response status
// and body. With no authStyle it sends the client credentials in the
// header and, if the provider refuses the client, again in the body. Any
// other refusal, such as a wrong password, is final: sending it twice
// would hide the real error and count as two failed logins.
func requestToken(ctx context.Context, client *http.Client, creds *credentials) (int, []byte, error) {
	styles := []string{creds.AuthStyle}
	if creds.AuthStyle == "" {
		styles = []string{authHeader, authBody}
	}

	var (
		status int
		body   []byte
	)

	for _, style := range styles {
		var err error

		status, body, err = sendTokenRequest(ctx, client, creds, style)
		if err != nil {
			return 0, nil, err
		}

		if !clientRefused(status, body) {
			break
		}
	}

	return status, body, nil
}

// clientRefused reports whether a response says the client credentials,
// as opposed to anything else in the request, were not accepted. The
// error code in the body decides when there is one. A 401 counts only
// when the body names no error, since a provider may also send 401 for a
// wrong password.
func clientRefused(status int, body []byte) bool {
	var reply struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &reply) == nil && reply.Error != "" {
		return reply.Error == "invalid_client"
	}

	return status == http.StatusUnauthorized
}

// sendTokenRequest makes one password grant request.
func sendTokenRequest(ctx context.Context, client *http.Client, creds *credentials, style string) (int, []byte, error) {
	form := url.Values{
		"grant_type": {"password"},
		"username":   {creds.Username},
		"password":   {creds.Password},
	}
	if len(creds.Scopes) > 0 {
		form.Set("scope", strings.Join(creds.Scopes, " "))
	}
	if style == authBody {
		form.Set("client_id", creds.ClientID)
		form.Set("client_secret", creds.ClientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, creds.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New("tokenUrl is not a valid URL")
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if style == authHeader && creds.ClientID != "" {
		// RFC 6749 section 2.3.1: the ID and secret are form encoded
		// before they are put in the header.
		req.SetBasicAuth(url.QueryEscape(creds.ClientID), url.QueryEscape(creds.ClientSecret))
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("token request: %w", withoutURL(err))
	}
	defer resp.Body.Close() //nolint:errcheck // nothing useful can be done with a failed close of a body already read

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse+1))
	if err != nil {
		return 0, nil, fmt.Errorf("token request: read response: %w", err)
	}
	if len(body) > maxTokenResponse {
		return 0, nil, errors.New("token request: response is too large")
	}

	return resp.StatusCode, body, nil
}

// withoutURL returns err without the URLs that the HTTP client adds to it.
// The cause is enough, and a URL can carry a secret in its query.
func withoutURL(err error) error {
	for {
		urlErr, ok := errors.AsType[*url.Error](err)
		if !ok {
			return err
		}

		err = urlErr.Err
	}
}
