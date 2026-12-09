# Dockerfile

# Build stage
FROM golang:1.26.12-alpine@sha256:e48d0fb2a2d1aa6959b08cc4424ac6ec0f166af3812b6beec13b56dfc401c674 AS builder

# Install build dependencies
RUN apk add --no-cache bash git make ca-certificates tzdata gcc musl-dev sqlite-dev npm nodejs

# Set working directory
WORKDIR /build


# Copy go.mod files first for better caching
COPY go.mod go.sum ./
COPY microgateway/go.mod microgateway/go.sum ./microgateway/

# Copy all source code
COPY . .


# Build frontend
RUN cd ui/admin-frontend && npm ci --ignore-scripts && PUBLIC_URL="." REACT_APP_API_URL="" CI=false npm run build

# Build documentation site
RUN cd docs/site && npm ci --ignore-scripts && npm run docs:build

# Build arguments for version information and edition
ARG EDITION=ce

# Remove enterprise module references for CE builds
RUN if [ "$EDITION" = "ce" ]; then \
        sed -i '/github.com\/TykTechnologies\/ai-studio-enterprise/d' go.mod; \
        sed -i '/github.com\/TykTechnologies\/ai-studio-enterprise/d' microgateway/go.mod; \
    fi

# Download dependencies
RUN go mod download

ARG VERSION=dev
ARG BUILD_HASH=unknown
ARG BUILD_TIME=unknown

# Build the binary. The root go.mod does not require the enterprise module:
# the enterprise build links its registrations in from enterprise/_coretests
# and resolves the module through enterprise.work.
RUN if [ "$EDITION" = "ent" ]; then \
        BUILD_TAGS="-tags enterprise"; \
        scripts/enterprise-link-tests.sh && export GOWORK=/build/enterprise.work; \
    else \
        BUILD_TAGS=""; \
    fi && \
    echo "Building tyk-ai-studio $EDITION edition with tags: $BUILD_TAGS" && \
    CGO_ENABLED=1 go build \
        $BUILD_TAGS \
        -ldflags="-w -s -X main.Version=${VERSION} -X main.BuildHash=${BUILD_HASH} -X main.BuildTime=${BUILD_TIME}" \
        -trimpath \
        -o tyk-ai-studio \
        .

# Runtime stage
FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

# apk upgrade picks up OS fixes newer than the pinned base digest.
RUN apk upgrade --no-cache && apk add --no-cache \
    ca-certificates \
    sqlite-libs \
    poppler-utils \
    wget

WORKDIR /app

# Copy binary from builder
COPY --from=builder /build/tyk-ai-studio ./tyk-ai-studio

# Copy the templates (only the .tmpl files; templates/ also holds Go source)
COPY templates/*.tmpl ./templates/

# Copy docs_links.json file
COPY config/docs_links.json ./config/docs_links.json

# Expose the required ports
EXPOSE 8080 9090 50051

# Run the binary directly
ENTRYPOINT ["./tyk-ai-studio"]
