# syntax=docker/dockerfile:1

# Build stages run on the build host and cross-compile to the target platform,
# so an arm64 host does not produce an amd64 binary (or vice versa).

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS builder
WORKDIR /build

# Copy the workspace too: while v2 is unreleased, go.work and .deps supply the
# local modules. After release, a plain go.mod build works without them.
COPY . .

ARG TARGETOS
ARG TARGETARCH

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /build/gateway ./cmd/gateway && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /build/upstream ./cmd/upstream

# Distroless static includes CA certificates and a nonroot user, and has no
# shell or package manager to widen the attack surface.
FROM gcr.io/distroless/static-debian13:nonroot

WORKDIR /

COPY --from=builder /build/gateway /gateway
COPY --from=builder /build/upstream /upstream

EXPOSE 8080 9090

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD ["/gateway", "--healthcheck"]

USER nonroot:nonroot

ENTRYPOINT ["/gateway"]
