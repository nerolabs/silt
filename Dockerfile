# The silt container image.
#
#   docker build -t silt .
#   docker run --rm -it -p 127.0.0.1:8080:8080 silt        # try a small local network
#   docker run ... silt daemon -join ...                   # any silt command
#
# The runtime stage has no RUN step, so building for another architecture needs no emulation:
# Go cross-compiles in the build stage and the rest is copied.
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags "-s -w" -o /out/silt ./cmd/silt \
 && mkdir -p /out/data

# bookworm-slim already has what the demo script uses: bash, grep, sed, awk and cmp.
FROM debian:bookworm-slim
COPY --from=build /out/silt /usr/local/bin/silt
COPY --chmod=755 packaging/container-entrypoint.sh /usr/local/bin/silt-entrypoint
COPY --chmod=755 examples/try-a-local-network.sh /usr/local/share/silt/try-a-local-network.sh
COPY LICENSE NOTICE /usr/local/share/silt/
# A node's identity, bond and stored pieces live here. Mount a volume on it to keep them.
COPY --from=build --chown=10001:10001 /out/data /data
VOLUME /data
WORKDIR /data
USER 10001:10001
EXPOSE 8080 4001
ENTRYPOINT ["silt-entrypoint"]
