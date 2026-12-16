# syntax=docker/dockerfile:1
# Build context is the parent directory (softrains-aivision/) so the local
# sibling module ../softrains-detector-ai-client and root CA cert are included:
#   docker build -f softrains-video-detector/docker/Dockerfile -t softrains-video-detector:latest ..

FROM golang:1.24-bookworm AS builder

WORKDIR /src

# Copy shared AI client module first for better layer caching.
COPY softrains-detector-ai-client/ /src/softrains-detector-ai-client/

# Download module dependencies for softrains-video-detector.
COPY softrains-video-detector/go.mod softrains-video-detector/go.sum /src/softrains-video-detector/
WORKDIR /src/softrains-video-detector
RUN go mod download

# Copy application source and compile headless binary.
# Uses CGO_ENABLED=1 with -tags headless so gocv/OpenCV is excluded while glibc/NSS
# remains available for mDNS (.local) hostname resolution via GODEBUG=netdns=cgo.
COPY softrains-video-detector/cmd/ /src/softrains-video-detector/cmd/
COPY softrains-video-detector/internal/ /src/softrains-video-detector/internal/
RUN CGO_ENABLED=1 GOOS=linux go build -tags headless -ldflags="-s -w" \
    -o /out/softrains-video-detector ./cmd/softrains-video-detector

FROM debian:bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive
ENV GODEBUG=netdns=cgo

RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates \
        ffmpeg \
        libnss-mdns \
        avahi-utils \
        tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && sed -ri 's/^hosts:.*/hosts: files mdns4_minimal [NOTFOUND=return] dns mdns4/' /etc/nsswitch.conf

# Install the Softrains root CA into the system trust store so analytics RPC and
# MQTT TLS endpoints signed by the Softrains CA verify cleanly.
COPY softrains-detector/certs/root-ca.crt /usr/local/share/ca-certificates/softrains-root-ca.crt
RUN update-ca-certificates

WORKDIR /workspace

COPY --from=builder /out/softrains-video-detector /usr/local/bin/softrains-video-detector
COPY softrains-video-detector/config.example.json /workspace/config.example.json
COPY softrains-video-detector/credentials.example.json /workspace/credentials.example.json

EXPOSE 8090

ENTRYPOINT ["/usr/local/bin/softrains-video-detector"]
CMD ["scan", "stream", "-config", "/workspace/config/config.json"]
