# The command-line client as a container, above all for its MCP server (docs/mcp.md):
#   docker build -f packaging/cli/Dockerfile -t ghcr.io/onurbaydas/virtomir-cli:dev .
#   docker run -i --rm -e VIRTOMIR_URL -e VIRTOMIR_TOKEN -e VIRTOMIR_FINGERPRINT ghcr.io/onurbaydas/virtomir-cli mcp
# The Go build runs on the builder's own platform and cross-compiles for the target one.
FROM --platform=$BUILDPLATFORM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/virtomir cmd/virtomir
COPY internal/attest internal/attest
COPY internal/ctinit internal/ctinit
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /virtomir ./cmd/virtomir

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/onurbaydas/VirtoMir" \
      org.opencontainers.image.description="VirtoMir from the command line, and its MCP server" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later" \
      io.modelcontextprotocol.server.name="io.github.onurbaydas/virtomir"
COPY --from=build /virtomir /usr/local/bin/virtomir
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/virtomir"]
