# The image published with each release. GoReleaser builds it from binaries
# it has already compiled, one for each platform in the build context.
#
# The runtime image holds the binary, CA certificates and nothing else: no
# shell and no package manager. It runs as a user without privileges.

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG TARGETPLATFORM

COPY LICENSE CREDITS /licenses/
COPY $TARGETPLATFORM/oauthproxy /usr/bin/oauthproxy

USER nonroot:nonroot
EXPOSE 8090

ENTRYPOINT ["/usr/bin/oauthproxy"]
