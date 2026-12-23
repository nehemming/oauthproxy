# Builds oauthproxy from the source in this directory:
#
#   docker build -t oauthproxy .
#
# The images published with each release are built by GoReleaser from
# build/release.Dockerfile, which produces the same image.

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /src
COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/oauthproxy .

# The runtime image holds the binary, CA certificates and nothing else: no
# shell and no package manager. It runs as a user without privileges.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY LICENSE CREDITS /licenses/
COPY --from=build /out/oauthproxy /usr/bin/oauthproxy

USER nonroot:nonroot
EXPOSE 8090

ENTRYPOINT ["/usr/bin/oauthproxy"]
