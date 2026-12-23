# Contributing

Contributions are welcome: bug reports, ideas, documentation and code.

## Reporting a bug

Check that the bug is still there in the latest release, and search the
[issues](https://github.com/nehemming/oauthproxy/issues), open and closed,
in case it is already known. If it is not, open an issue with:

- what you ran, with any credentials removed,
- what you expected to happen,
- what happened, including the log output.

Do not report a security vulnerability in an issue. See
[SECURITY.md](SECURITY.md).

## Changing the code

For anything larger than a small fix, open an issue first, so the approach
can be agreed before you spend time on it.

You need Go 1.27.5 or later, [golangci-lint](https://golangci-lint.run) v2
and `make`. Docker and [GoReleaser](https://goreleaser.com) are needed only
for `make snapshot`.

```sh
make check      # everything CI checks: lint, tests, vulnerability scan
make fuzz       # run each fuzz target for a short time
make snapshot   # build a full release locally without publishing it
```

Some things to keep to:

- The module uses the Go standard library alone. Adding a dependency needs a
  good reason, and the linter refuses an import that is not allowed in
  `.golangci.yml`.
- New behaviour comes with tests. Coverage below 90% fails CI.
- Nothing that carries a credential or a token is written to the log.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org),
  for example `fix: refuse a path with no leading slash`. The release notes
  are built from them.

To submit a change, fork the repository, make the change on a branch and
open a pull request against `master`. CI must pass before a pull request is
merged.

## Releasing

Pushing a tag of the form `v1.2.3` runs the release workflow, which builds
and publishes the binaries, Linux packages and container image.
