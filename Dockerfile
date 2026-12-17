# wmbus-bridge and wmbus-relay, with the rtl-sdr tools for -source rtl_sdr.
# Built for linux/amd64 and linux/arm64 by CI (.github/workflows/ci.yml).
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -X main.version=$VERSION" -o /out/ ./cmd/wmbus-bridge ./cmd/wmbus-relay

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends rtl-sdr \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /usr/local/bin/
# Unprivileged; a local dongle needs the device passed in (and its group).
USER 65532:65532
EXPOSE 9101
ENTRYPOINT ["/usr/local/bin/wmbus-bridge"]
CMD ["-help"]
