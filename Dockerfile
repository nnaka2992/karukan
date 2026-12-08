# karukan's image: docker build -f Dockerfile .
# The Go version is mise's (checked by tools/consistency). The binary is
# static and reproducible: no cgo, paths or build ids of the builder.
FROM docker.io/library/golang:1.27.3-trixie@sha256:af1bfc2614ebb1dbd31af514b78740fd678850e76498762b425ecee4c5c6ea80 AS go
ENV GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=amd64
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
# The API's specification, which the MCP tools read their schemas from.
COPY api/ api/
COPY internal/ internal/
RUN go build -trimpath -buildvcs=false -ldflags=-buildid= -o /out/karukan .

# Nothing but the binary and a non-root user: distroless static on Debian 13,
# nonroot (the digest of 2026-11-12; the next one was not yet 15 days old).
FROM gcr.io/distroless/static-debian13@sha256:aafe993665bf6200db38a02c11a9351e782a84b6a45e7f33b6695638c88e3931
COPY --from=go /out/karukan /karukan
# distroless' nonroot, as numbers: Kubernetes' runAsNonRoot can only check a
# numeric user.
USER 65532:65532
ENTRYPOINT ["/karukan"]
