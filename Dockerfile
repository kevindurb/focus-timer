# syntax=docker/dockerfile:1

# Cross-compile both architectures on the build host; no QEMU needed.
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/focusd ./cmd/focusd

# Distroless static includes CA certificates and runs unprivileged; no shell.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/focusd /focusd

USER nonroot:nonroot
ENV DATA_DIR=/data \
    LISTEN_ADDR=:8080
VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/focusd"]
