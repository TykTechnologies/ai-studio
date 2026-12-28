# Security Configuration

This page describes the security settings of the microgateway.

## Overview

Security configuration features:
- **Encryption**: AES-256 encryption for sensitive data storage
- **Authentication**: API tokens with scopes and an optional expiry
- **TLS Support**: HTTPS and gRPC TLS encryption
- **Secret Management**: Secure handling of API keys and credentials

## Encryption Configuration

### Data Encryption
```bash
# AES encryption for sensitive data
ENCRYPTION_KEY=<exactly-32-characters>

# Key requirements:
# - Exactly 32 characters (256-bit AES)
# - Cryptographically secure random generation
# - Stored securely (environment variables, secret management)

# Generate secure encryption key
ENCRYPTION_KEY=$(openssl rand -hex 16)  # 32 hex chars = 16 bytes
```

### Hub-and-Spoke Encryption

On an edge, set `ENCRYPTION_KEY` to the same value as AI Studio's `MICROGATEWAY_ENCRYPTION_KEY`. AI Studio uses that key to encrypt the credentials it sends to edges, and its control server does not start without it. The Microgateway does not read `MICROGATEWAY_ENCRYPTION_KEY`.

## TLS Configuration

### HTTPS Configuration
```bash
# Enable HTTPS
TLS_ENABLED=true
TLS_CERT_PATH=/etc/ssl/certs/microgateway.crt
TLS_KEY_PATH=/etc/ssl/private/microgateway.key
```

Put intermediate certificates in the `TLS_CERT_PATH` file, after the server certificate.

### Generate TLS Certificates
```bash
# Self-signed certificate (development)
openssl req -x509 -newkey rsa:4096 \
  -keyout microgateway.key -out microgateway.crt \
  -days 365 -nodes \
  -subj "/CN=microgateway.local"

# Production certificate (Let's Encrypt)
certbot certonly --standalone \
  -d microgateway.company.com \
  --cert-path /etc/ssl/certs/microgateway.crt \
  --key-path /etc/ssl/private/microgateway.key
```

### gRPC TLS (Hub-and-Spoke)
```bash
# Control instance TLS
GRPC_TLS_ENABLED=true
GRPC_TLS_CERT_PATH=/etc/ssl/certs/control.crt
GRPC_TLS_KEY_PATH=/etc/ssl/private/control.key

# Edge instance TLS
EDGE_TLS_ENABLED=true
EDGE_TLS_CA_PATH=/etc/ssl/certs/ca.crt
EDGE_TLS_CERT_PATH=/etc/ssl/certs/edge.crt
EDGE_TLS_KEY_PATH=/etc/ssl/private/edge.key
EDGE_SKIP_TLS_VERIFY=false
```

## Authentication Configuration

### Token Authentication
```bash
# Create a token that expires after 24 hours
mgw token create --app-id=1 --name="CI token" --expires=24h
```

A token created without `--expires` does not expire. Tokens are random values, not JWTs. `JWT_SECRET` signs nothing: when it is not set, the microgateway only prints a warning at startup.

On an edge, these settings control how long the result of a token check is cached:
```bash
EDGE_TOKEN_CACHE_ENABLED=true
EDGE_TOKEN_CACHE_TTL=5m
EDGE_TOKEN_CACHE_MAX_SIZE=1000
```

### Authentication Scopes

Set the scopes of a token with `mgw token create --scopes`. The management API needs the `admin` scope or `*`. The microgateway checks no other scope of these tokens.

## Access Control

### Rate Limiting

A microgateway managed by AI Studio enforces the rate-limit rules set there for
each LLM. See [Rate Limiting](../../../docs/site/docs/rate-limiting.md). A
standalone microgateway has no built-in rate limiter. Plugins can limit too: `examples/plugins/studio/llm-rate-limiter-multiphase/` (requests,
tokens and concurrency per app, user and model, with a Studio dashboard) and
`microgateway/plugins/examples/rate_limiter/` (minimal pre-auth RPM).

### CORS Configuration
```bash
# Origins a browser may call the tool and MCP endpoints (/tools/) and the
# OAuth protected resource metadata from. Any origin when not set.
CORS_ALLOWED_ORIGINS=https://dashboard.company.com,https://app.company.com
```

## Size Limits
```bash
# In bytes
PROXY_MAX_REQUEST_BODY_BYTES=67108864
GATEWAY_MAX_RESPONSE_SIZE=52428800
```

## Secrets Management

### Environment Variables
```bash
# Use environment variables for secrets
ENCRYPTION_KEY=${ENCRYPTION_KEY}
DATABASE_DSN=postgres://user:${DB_PASSWORD}@host:port/db

# Never hardcode secrets in configuration files
```

### External Secret Management
```bash
# HashiCorp Vault integration
export ENCRYPTION_KEY=$(vault kv get -field=encryption_key secret/microgateway)

# AWS Secrets Manager
export ENCRYPTION_KEY=$(aws secretsmanager get-secret-value \
  --secret-id microgateway/encryption-key \
  --query SecretString --output text)

# Kubernetes secrets
export ENCRYPTION_KEY=$(kubectl get secret microgateway-secrets \
  -o jsonpath='{.data.encryption-key}' | base64 -d)
```

### Changing the Encryption Key

`ENCRYPTION_KEY` does not support an old and a new key side by side. After you change it, API tokens and secrets stored with the old key no longer work.

## Security Deployment Examples

### Development Security
```bash
# Minimal security for development
TLS_ENABLED=false
ENCRYPTION_KEY=<exactly-32-characters>
LOG_LEVEL=debug
```

### Production Security
```bash
TLS_ENABLED=true
TLS_CERT_PATH=/etc/ssl/certs/microgateway.crt
TLS_KEY_PATH=/etc/ssl/private/microgateway.key

ENCRYPTION_KEY=${ENCRYPTION_KEY}  # On an edge: AI Studio's MICROGATEWAY_ENCRYPTION_KEY

# NEW: Plugin security
PLUGIN_COMMAND_ALLOWLIST=/usr/bin,/usr/local/bin,python,docker
PLUGIN_BLOCK_INTERNAL_URLS=true
OCI_PLUGINS_REQUIRE_SIGNATURE=true   # Checked in Enterprise Edition only
OCI_PLUGINS_ALLOWED_REGISTRIES=registry.company.com,ghcr.io
```

## Security Best Practices

### Key Management
```bash
# Generate cryptographically secure keys
ENCRYPTION_KEY=$(openssl rand -hex 16)

# Store keys securely
# - Use environment variables
# - Use external secret management
# - Never commit keys to version control
```

### Network Security
```bash
# TLS best practices
# - Use TLS 1.2 minimum, prefer TLS 1.3
# - Use strong cipher suites
# - Enable certificate validation
# - Use proper certificate chain

# Network isolation
# - Deploy in private subnets
# - Use security groups/firewalls
# - Limit network access to necessary ports
# - Monitor network traffic patterns
```

### Authentication Security
```bash
# Token security
# - Set appropriate token expiration times
# - Implement token rotation
# - Monitor token usage patterns

# Credential security
# - Implement credential rotation
# - Monitor authentication failures
# - Lock accounts after failed attempts
```

## Plugin Security

### Plugin Command Validation
```bash
# Checked when a plugin is created through this Microgateway's management API.
# On an edge, plugins come from AI Studio, and the two settings below have no
# effect.

# Optional: Log a warning for commands that match none of these patterns.
# They are not blocked.
PLUGIN_COMMAND_ALLOWLIST=/usr/bin,/usr/local/bin,python,node,docker

# Optional: Block commands that name an internal address, also one without a
# URL such as 127.0.0.1:8080 (default: warn only)
PLUGIN_BLOCK_INTERNAL_URLS=false  # Set to true in production to block
PLUGIN_BLOCK_INTERNAL_URLS=true

# Security validations performed automatically:
# ❌ BLOCKED: Path traversal attempts (../)
# ❌ BLOCKED: URLs whose host is internal, unless ALLOW_INTERNAL_NETWORK_ACCESS=true
#    or the host is in LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS
# ⚠️  WARNED: Absolute paths outside standard directories
# ⚠️  WARNED: Other internal addresses (127.x, 192.168.x, 10.x)
# ⚠️  WARNED: Commands not in allowlist (if configured)

# Security warnings generated:
# ⚠️  PLUGIN SECURITY WARNING: Plugin command uses absolute path outside standard directories
# ⚠️  PLUGIN SECURITY WARNING: Plugin command may target internal network address
# ⚠️  PLUGIN SECURITY WARNING: Plugin command not in PLUGIN_COMMAND_ALLOWLIST
# ℹ️  PLUGIN INFO: No PLUGIN_COMMAND_ALLOWLIST configured. Set this environment variable to restrict plugin commands in production.
```

### Plugin Verification
```bash
# Refuse OCI plugins without a valid signature (default: true).
# Enterprise Edition only: Community Edition does not verify signatures.
OCI_PLUGINS_REQUIRE_SIGNATURE=true

# Your own signing keys, by content or by file
OCI_PLUGINS_PUBKEY_1="$(cat /path/to/cosign.pub)"
OCI_PLUGINS_PUBKEY_FILE_CI=/path/to/ci-cosign.pub
```

See [Signature Verification](../../../docs/site/docs/plugins-deployment.md#signature-verification).

### Plugin Distribution Security
```bash
# Refuse OCI plugins from any other registry (not set: all are allowed)
OCI_PLUGINS_ALLOWED_REGISTRIES=registry.company.com,ghcr.io
```

## Security Testing

### Vulnerability Assessment
```bash
# Security scanning tools
# Install gosec for Go security analysis
go install github.com/securecodewarrior/gosec/v2/cmd/gosec@latest

# Run security scan
gosec ./...

# Example results:
# - Hardcoded credentials
# - Weak cryptographic practices
# - SQL injection vulnerabilities
# - Path traversal issues
```

### Penetration Testing
```bash
# Basic security testing
# Test authentication bypass
curl -X GET http://localhost:8080/api/v1/llms
# Should return 401 Unauthorized
```

## Incident Response

### Security Incident Handling
```bash
# Incident response procedures
# 1. Identify security event
# 2. Isolate affected systems
# 3. Analyze attack vectors
# 4. Implement containment measures
# 5. Eradicate threats
# 6. Recover normal operations
# 7. Document lessons learned

# Emergency procedures
# Revoke compromised tokens
mgw token revoke compromised-token

# Disable compromised applications
mgw app update 1 --active=false
```

## Troubleshooting Security

### Authentication Issues
```bash
# Test token validation
mgw token validate $TOKEN

# Review authentication logs
grep "auth" /var/log/microgateway/microgateway.log
```

### TLS Issues
```bash
# Check certificate validity
openssl x509 -in /etc/ssl/certs/microgateway.crt -text -noout

# Test TLS connection
openssl s_client -connect localhost:8080 -servername microgateway.local

# Check certificate expiration
openssl x509 -in /etc/ssl/certs/microgateway.crt -noout -dates
```

---

For performance optimization, see [Performance Tuning](performance.md). For monitoring setup, see [Monitoring Configuration](monitoring.md).
