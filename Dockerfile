# Targets: dev (toolchain and linters, runs as the host user, ADR 0020) and prod (static binary, non-root).
# Versions are pinned; bump them deliberately.

# dev and build share the toolchain image; the Debian variant has gcc, which `go test -race` needs.
FROM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS toolchain

FROM toolchain AS dev
ARG GOLANGCI_LINT_VERSION=v2.15.0
ARG GOVULNCHECK_VERSION=v1.10.0
# Install the tools with the pinned Go so they are built against it.
RUN GOBIN=/usr/local/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION} \
    && GOBIN=/usr/local/bin go install golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}
# /cache is mounted as a named volume; a volume copies the permissions of this directory
# on first use, so any host uid can write to it. HOME is writable for the same reason.
RUN mkdir -p /cache/bin && chmod -R 0777 /cache
ENV HOME=/cache \
    GOCACHE=/cache/go-build \
    GOMODCACHE=/cache/go-mod \
    GOLANGCI_LINT_CACHE=/cache/golangci-lint \
    GOFLAGS=-buildvcs=false \
    PATH=/cache/bin:${PATH}
WORKDIR /src
CMD ["sh", "-c", "go build -o /cache/bin/metering ./cmd/metering && exec metering"]

FROM toolchain AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/metering ./cmd/metering

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS prod
COPY --from=build /out/metering /usr/local/bin/metering
USER nonroot:nonroot
ENTRYPOINT ["metering"]
