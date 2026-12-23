# Changelog

Notable changes to oauthproxy. Versions follow
[Semantic Versioning](https://semver.org).

## 0.1.0 - 2026-12-23

A rewrite on the Go standard library, with no other dependencies.

### Added

- HTTPS: `--tls-cert` and `--tls-key` serve HTTPS instead of HTTP (#2).
- `--address` sets the address to listen on. Plain HTTP on an address that
  is not a loopback address is refused unless `--allow-plain-http` is given.
- The `client_credentials` and `refresh_token` grant types, with
  `--grant-types` to choose which are accepted (#4).
- `GET /healthz` reports that the proxy is running.
- An `Age` header on responses served from the cache.
- Limits on the calls to the provider that may be waiting: a call waits for
  its turn no longer than the request timeout, and at most 256 may be
  waiting or in progress. Beyond either the proxy answers `503`.
- A flag for every setting, and durations with a unit, such as `90s`.
- `authStyle` in the credentials file of the `request` command.
- A `version` command.

### Changed

- The cache is keyed by an HMAC-SHA-256 of the request under a random key
  held only by the process. Credentials are no longer kept in memory after
  a request is answered (#3).
- The posted form is passed to the provider as received. Parameters the
  proxy does not know, such as `audience`, are no longer dropped.
- Requests for the same token that arrive together share one call to the
  provider.
- A token is no longer served from the cache in the last 30 seconds of its
  life, or the last tenth for a short-lived token, and never in its last
  second. A token that lasts a second or less is not cached.
- A request path with an escaped slash, or any other escape that would be
  changed on the way to the provider, is refused.
- A token served from the cache has `expires_in` set to the time it has
  left. The rest of the body is unchanged.
- The life of a token is counted from when the request for it was sent, not
  from when the response arrived.
- A token whose `expires_in` cannot be a life, such as `0`, is not cached.
- A setting the configuration file sets to an empty string or an empty
  list is set to nothing, and is no longer replaced by its default.
- Only `Content-Type`, `Content-Language`, `WWW-Authenticate`, `Retry-After`
  and `Location` are passed on from the provider's response headers.
- A redirect from the provider is passed back, and is neither followed nor
  cached.
- The age of a cached response is measured on the wall clock, so a token
  that expired while the machine was asleep is not served.
- The proxy's own errors use the codes of RFC 6749: `invalid_request`,
  `unsupported_grant_type`, `server_error` and `temporarily_unavailable`. A
  provider that cannot be reached is `502`, or `504` on a timeout, and no
  longer `400`. The wrong method on a token path is `405`.
- The `request` command prints the response body, as documented, and fails
  when the response is not a success. It sends the client credentials a
  second time, in the form, only when the provider refuses the client.
- The minimums on the cache time, request timeout and shutdown period are
  removed. Each must be greater than zero.
- The configuration file is a defined subset of YAML, and a name it does not
  know is an error.
- Logs are written with `log/slog`. A request path is logged without line
  breaks and cut to 256 bytes.
- Go 1.27.5 or later is needed to build.

### Fixed

- The environment variables in the README are now read. They were not,
  because the variable looked up had a dot in its name.
- The token's expiry is read from `expires_in`. It was read from a field no
  provider sends, so the cache time was never shortened.
- A response larger than 1 MiB is refused and no longer truncated.
- A request path containing `?`, `#` or `..` can no longer change the
  downstream URL.
- A request still in progress when the shutdown period ends can no longer
  cause a panic, and the data races on the shutdown flag are gone.
- The cache is capped at 1024 responses.

### Removed

- The Dockerfile and the Docker images. A release is binaries and Linux
  packages only.
- The Homebrew formula.
- Building with CircleCI and CI Rocket, in favour of GitHub Actions.
