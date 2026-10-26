# Stage 1: Build static binary
FROM golang:1.26-alpine AS builder

WORKDIR /app

# Copy module definition and source code (zero external dependencies)
COPY go.mod ./
COPY . .

# Compile static binary with optimizations and stripped debug symbols
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /bin/mini-redis .

# Stage 2: Minimal runtime image
FROM alpine:3.20

# Create unprivileged system user and persistent data directory
RUN addgroup -S miniredis && adduser -S miniredis -G miniredis && \
    mkdir -p /data && chown -R miniredis:miniredis /data

COPY --from=builder /bin/mini-redis /usr/local/bin/mini-redis

WORKDIR /data
USER miniredis:miniredis

# Persistent storage volume
VOLUME ["/data"]

# Expose default TCP port
EXPOSE 8080

# Graceful shutdown signal: main.go catches SIGTERM and flushes AOF/snapshots
STOPSIGNAL SIGTERM

ENTRYPOINT ["/usr/local/bin/mini-redis"]
CMD ["-dir", "/data", "-port", "8080", "-appendonly=true", "-appendfsync=everysec"]
