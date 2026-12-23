# Security policy

## Supported versions

Fixes are made to the latest release only.

## Reporting a vulnerability

Please do not open a public issue for a security problem.

Report it privately through GitHub: on the repository's
[Security tab](https://github.com/nehemming/oauthproxy/security), choose
"Report a vulnerability". Say what the problem is, how to reproduce it and
what an attacker could do with it.

You can expect an acknowledgement within a week. Once a fix is released the
report is published as a security advisory, with credit to you unless you
prefer otherwise.

## Scope

oauthproxy is a tool for development and test environments. It holds tokens
in memory and answers anyone who can reach it and present credentials. See
the Security section of the [README](README.md#security) for what it does
and does not protect against. Reports are especially welcome on:

- credentials or tokens reaching the log, an error message or the disk,
- a request that makes the proxy call any host other than the configured
  provider, or a path outside the configured base path,
- one caller being served a token that belongs to different credentials,
- a request that crashes the proxy or makes it use memory without bound.
