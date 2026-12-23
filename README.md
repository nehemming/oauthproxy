# oauthproxy

A caching proxy for OAuth 2.0 token requests.

[![CI](https://github.com/nehemming/oauthproxy/actions/workflows/ci.yml/badge.svg)](https://github.com/nehemming/oauthproxy/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nehemming/oauthproxy)](https://github.com/nehemming/oauthproxy/releases/latest)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

## What it is for

A test suite that logs in to a real identity provider on every test soon
meets the provider's rate limit. oauthproxy sits between the tests and the
provider. The first request for a token goes through to the provider; every
later request with the same credentials gets the same answer from memory,
until the token is close to expiring. The tests change one thing: the token
URL they call.

oauthproxy keeps its cache in memory and writes nothing to disk. It is a
tool for development and test environments, not a production component.

## Install

With Go 1.27.5 or later:

```sh
go install github.com/nehemming/oauthproxy@latest
```

Each [release](https://github.com/nehemming/oauthproxy/releases/latest) has
binaries for Linux, macOS and Windows, and `deb`, `rpm` and `apk` packages.

A container image is published with each release:

```sh
docker pull ghcr.io/nehemming/oauthproxy
```

## Run the proxy

```sh
oauthproxy serve --downstream https://provider.example/tenant
```

The proxy listens on `127.0.0.1:8090`. Point the tests at it in place of
the provider:

```
the tests call      http://127.0.0.1:8090/v1/token
the proxy calls     https://provider.example/tenant/v1/token
```

The path and query of each request are added to the downstream URL. The
host always comes from `--downstream`.

### Which requests are answered

| Request | Answer |
|-|-|
| `POST` to a path ending in `/token` | The token response, from the cache or the provider |
| `GET /healthz` | `200` while the proxy is running |
| Anything else | `404`, or `405` for the wrong method on a path above |

A token request must be a form post with one `grant_type`. The proxy accepts
`password`, `client_credentials` and `refresh_token`; `--grant-types` narrows
the list. Any other grant type is refused with `400 unsupported_grant_type`
and never reaches the provider.

The form is passed to the provider as it was received, including parameters
the proxy does not know, such as `audience`. Client credentials may be in the
form or in a Basic `Authorization` header, and are passed on the same way.

### What is cached

Two requests share a cached answer when the provider would see no
difference between them: the same path, query, client credentials and form.

- A response is kept for `cacheTTL`, 15 minutes by default.
- A successful response with `expires_in` is kept no longer than the token
  lasts, less a margin of 30 seconds (or a tenth of the token's life, if
  that is shorter), so the cache never hands out a token about to expire.
- Refusals, with a status from 400 to 499, are kept as well. Sending bad
  credentials again would get the same refusal and count against the rate
  limit. If the cause of a refusal has been put right at the provider,
  restart the proxy to forget it.
- Responses with status 500 and above, 429, and redirects are not kept. The
  next request tries the provider again.

A response served from the cache is the provider's own body with one
change: `expires_in` is the time the token has left, in whole seconds, and
not the time it had when it was issued. A client that works out the expiry
from it gets the right answer. The response also carries an `Age` header,
the number of seconds since the provider issued it.

Requests for the same token that arrive together wait for one call to the
provider. `poolSize` limits how many calls are in progress at once. A call
waits for its turn no longer than `timeout`, and at most 256 calls may be
waiting or in progress; beyond either limit the proxy answers `503`.

The cache holds at most 1024 responses. Of the provider's response headers,
`Content-Type`, `Content-Language`, `WWW-Authenticate`, `Retry-After` and
`Location` are passed on. Every response is marked `Cache-Control: no-store`.

## Configuration

Each setting is read from its flag, then its environment variable, then the
configuration file, and otherwise takes its default.

| Flag | Environment variable | File | Default | Meaning |
|-|-|-|-|-|
| `--downstream` | `OAP_SERVE_DOWNSTREAM` | `downstream` | none, required | Base URL of the provider |
| `--address` | `OAP_SERVE_ADDRESS` | `address` | `127.0.0.1` | Address to listen on |
| `--port` | `OAP_SERVE_PORT` | `port` | `8090` | Port to listen on |
| `--cache-ttl` | `OAP_SERVE_CACHETTL` | `cacheTTL` | `15` | Longest time a response is cached, in minutes |
| `--timeout` | `OAP_SERVE_TIMEOUT` | `timeout` | `30` | Time allowed for the provider to answer, in seconds |
| `--shutdown` | `OAP_SERVE_SHUTDOWN` | `shutdown` | `10` | Time allowed for requests to finish on shutdown, in seconds |
| `--pool-size` | `OAP_SERVE_POOLSIZE` | `poolSize` | `2` | Calls to the provider allowed at once |
| `--grant-types` | `OAP_SERVE_GRANTTYPES` | `grantTypes` | `password,client_credentials,refresh_token` | Grant types accepted |
| `--tls-cert` | `OAP_SERVE_TLSCERT` | `tlsCert` | none | PEM certificate file, to serve HTTPS |
| `--tls-key` | `OAP_SERVE_TLSKEY` | `tlsKey` | none | PEM private key file for the certificate |
| `--allow-plain-http` | `OAP_SERVE_ALLOWPLAINHTTP` | `allowPlainHTTP` | `false` | Allow HTTP on an address that is not a loopback address |
| `--silent` | `OAP_SERVE_SILENT` | `silent` | `false` | Write no log output |

The three times also accept a duration with a unit, such as `90s` or
`1h30m`.

### Configuration file

`--config` names the file. Without it the proxy looks for `.oauthproxy`,
`.oauthproxy.yaml` or `.oauthproxy.yml` in the working directory and then in
the home directory.

```yaml
serve:
  downstream: https://provider.example/tenant
  port: 8090
  cacheTTL: 15
  grantTypes: [password, client_credentials]
```

The file is a `serve:` heading with one indented `name: value` line for each
setting. Values may be quoted, `#` starts a comment, and a list is written on
one line in square brackets. That is the whole format: it is a small part of
YAML, and the proxy reports anything else as an error. A name it does not
know is an error too, so a misspelling is not silently ignored.

## HTTPS

Give the proxy a certificate and key and it serves HTTPS on its port, and
no longer HTTP:

```sh
oauthproxy serve --downstream https://provider.example/tenant \
  --tls-cert cert.pem --tls-key key.pem
```

TLS 1.2 is the oldest version accepted.

Token requests carry passwords and client secrets. The proxy therefore
refuses to serve plain HTTP on any address other than a loopback address.
To listen elsewhere, configure TLS, or pass `--allow-plain-http` to accept
that the credentials will cross that network unencrypted.

## Docker

Inside a container the loopback address cannot be reached from outside, so
the proxy has to listen on all of the container's addresses. Publish the
port on the host's loopback address only:

```sh
docker run --rm -p 127.0.0.1:8090:8090 ghcr.io/nehemming/oauthproxy \
  serve --downstream https://provider.example/tenant \
  --address 0.0.0.0 --allow-plain-http
```

The image contains the binary and CA certificates and runs as a user
without privileges. It has no shell.

## Check a set of credentials

`oauthproxy request` sends one password grant and prints the response. Use
it to check credentials against the provider, then again through the proxy.

```sh
oauthproxy request .secrets.json
```

```json
{
  "api": {
    "tokenUrl": "http://127.0.0.1:8090/v1/token",
    "username": "<username>",
    "password": "<password>",
    "clientId": "<client id>",
    "clientSecret": "<client secret>",
    "scopes": ["openid"]
  }
}
```

The response body is written to standard output, and the command fails if
the response is not a success. The client ID and secret are sent in a Basic
header and, if the provider refuses the client, again in the form. Add
`"authStyle": "header"` or `"authStyle": "body"` to send them one way only.

Take care with a file of credentials. Keep it readable by you alone; the
command warns if others can read it. This repository's `.gitignore` and
`.dockerignore` exclude files named `.secrets*`.

## Security

- Credentials are held in memory only while a request is being answered.
  The cache is keyed by an HMAC-SHA-256 of the request under a random key
  that is made at start-up and never leaves the process.
- Cached token responses are held in memory until they expire. Anyone who
  can read the memory of the process can read them.
- Anyone who can reach the proxy and knows a set of credentials gets a
  token for them, as they would from the provider. Keep the proxy on the
  loopback address, or behind TLS on a network you trust.
- Credentials, tokens and query strings are never written to the log.
- A request path is written to the log without line breaks and cut to 256
  bytes, so a request cannot forge a log entry or fill the log.
- A redirect from the provider is passed back to the caller and not
  followed, so credentials are only ever sent to the configured host.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Development

```sh
make check      # lint, test under the race detector, scan for vulnerabilities
make fuzz       # run each fuzz target for a short time
make snapshot   # build a full release locally without publishing it
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache License 2.0](LICENSE). Copyright 2018-2026 Neil Hemming.

## Third-party material

oauthproxy is built on the Go standard library alone. It has no other
dependencies.

| Material | Where it is | Owner | Licence |
|-|-|-|-|
| Go standard library | Compiled into every binary | The Go Authors | BSD 3-Clause; the text is in [CREDITS](CREDITS) |
| Distroless `static` base image | The container image | Google LLC and the Debian project | The image definition is Apache-2.0. The Debian packages in it (`base-files`, `ca-certificates`, `media-types`, `netbase`, `tzdata`) each carry their own licence, under `/usr/share/doc` in the image |

The released archives, Linux packages and container image include `LICENSE`
and `CREDITS`.

OAuth 2.0 is specified in [RFC 6749](https://www.rfc-editor.org/rfc/rfc6749),
D. Hardt, Ed., "The OAuth 2.0 Authorization Framework", October 2012. The
error codes in the proxy's own replies follow section 5.2 of that document.

Go is a trademark of Google LLC. Docker is a trademark of Docker, Inc. Their
use here is to describe what this software works with, and implies no
endorsement.
