# deployments/Dockerfile

# Build stage
FROM golang:1.26.12-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS builder

# Install build dependencies
RUN apk add --no-cache git make ca-certificates tzdata gcc musl-dev sqlite-dev

# Set working directory
WORKDIR /build


# Copy parent project go.mod first (for the replace directive)
COPY go.mod go.sum ./
COPY microgateway/go.mod microgateway/go.sum ./microgateway/

# Copy all source code needed for the replace directive
COPY . .


# Change to microgateway directory
WORKDIR /build/microgateway

# No "go mod download" here: it needs enterprise/go.mod, which a checkout
# without the enterprise submodule does not have. go build downloads what the
# edition needs.

# Build arguments for version information and edition
ARG VERSION=dev
ARG BUILD_HASH=unknown
ARG BUILD_TIME=unknown
ARG EDITION=ce

# Set build tags based on edition
# For CE: no build tags
# For ENT: -tags enterprise
RUN if [ "$EDITION" = "ent" ]; then \
        BUILD_TAGS="-tags enterprise"; \
    else \
        BUILD_TAGS=""; \
    fi && \
    echo "Building microgateway $EDITION edition with tags: $BUILD_TAGS" && \
    CGO_ENABLED=1 go build \
        $BUILD_TAGS \
        -ldflags="-w -s -X main.Version=${VERSION} -X main.BuildHash=${BUILD_HASH} -X main.BuildTime=${BUILD_TIME}" \
        -trimpath \
        -o microgateway \
        ./cmd/microgateway

RUN if [ "$EDITION" = "ent" ]; then \
        BUILD_TAGS="-tags enterprise"; \
    else \
        BUILD_TAGS=""; \
    fi && \
    CGO_ENABLED=1 go build \
        $BUILD_TAGS \
        -ldflags="-w -s -X main.Version=${VERSION} -X main.BuildHash=${BUILD_HASH} -X main.BuildTime=${BUILD_TIME}" \
        -trimpath \
        -o mgw \
        ./cmd/mgw

# Runtime stage
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

# Install runtime dependencies including sqlite for database operations
# apk upgrade picks up OS fixes newer than the pinned base digest.
RUN apk upgrade --no-cache && apk add --no-cache \
    ca-certificates \
    tzdata \
    sqlite \
    wget \
    curl

# Create non-root user
RUN addgroup -g 1000 gateway && \
    adduser -D -u 1000 -G gateway gateway

# Set working directory
WORKDIR /app

# Copy binaries from builder
COPY --from=builder /build/microgateway/microgateway ./
COPY --from=builder /build/microgateway/mgw ./

# Create necessary directories with proper permissions
RUN mkdir -p /app/data /app/logs /app/plugins && \
    chown -R gateway:gateway /app

# Switch to non-root user
USER gateway

# Expose ports - 8080 for HTTP, 50051 for gRPC control server
EXPOSE 8080 50051

# Health check using the built-in health endpoint
HEALTHCHECK --interval=30s --timeout=10s --start-period=15s --retries=3 \
    CMD wget -q -O /dev/null http://localhost:8080/health || exit 1

# Set default environment variables for microgateway
ENV SERVER_HOST=0.0.0.0
ENV SERVER_PORT=8080
ENV DATABASE_TYPE=sqlite
ENV DATABASE_DSN=file:./data/microgateway.db?mode=rwc
ENV LOG_LEVEL=info
ENV LOG_FORMAT=json
ENV GATEWAY_MODE=standalone

# Labels for better image management
LABEL org.opencontainers.image.title="Tyk AI Microgateway"
LABEL org.opencontainers.image.description="AI/LLM Gateway for secure, governed, and scalable AI integration"
LABEL org.opencontainers.image.source="https://github.com/TykTechnologies/midsommar"
LABEL org.opencontainers.image.vendor="Tyk Technologies"

# Run the microgateway server by default
ENTRYPOINT ["./microgateway"]