---
section: upgrade
group: Gateway
---
- **Settings that never had an effect are gone from the Microgateway docs.** The security and performance pages in `microgateway/docs/config/` listed 122 environment variables that the Microgateway has never read. If you set one of them, nothing changes when you remove it, but you never had the protection its name suggests. On the security page these included:
  - **Audit log:** `AUDIT_*`, `LOG_SECURITY_EVENTS`, `LOG_AUTH_FAILURES`, `LOG_IP_WHITELIST_VIOLATIONS`. The Microgateway writes no `audit.log` file.
  - **Redaction and personal data:** `REDACT_*`, `REDACTION_PATTERNS`, `ENABLE_PII_DETECTION`, `PII_REDACTION_ENABLED`, `PHI_REDACTION_ENABLED`, `ANONYMIZE_ANALYTICS`.
  - **Compliance modes (GDPR, HIPAA, SOC 2) and data residency:** for example `GDPR_COMPLIANCE_MODE`, `HIPAA_COMPLIANCE_MODE`, `COMPLIANCE_MODE`, `ENCRYPT_ALL_DATA`, `DATA_RESIDENCY_ENFORCEMENT`, `ALLOWED_REGIONS`.
  - **Request validation and security headers:** `ENABLE_REQUEST_VALIDATION`, `VALIDATE_JSON_PAYLOADS`, `SANITIZE_USER_INPUT`, `REJECT_MALFORMED_REQUESTS`, `SECURITY_HEADERS_ENABLED`.
  - **Tokens, scopes and keys:** `ENABLE_TOKEN_VALIDATION`, `ENABLE_SCOPE_VALIDATION`, `STRICT_SCOPE_ENFORCEMENT`, `TOKEN_ROTATION_ENABLED`, `API_KEY_ROTATION_*`, `ENCRYPT_API_KEYS`.
  - **TLS:** `TLS_MIN_VERSION`, `TLS_CA_CERT_PATH`.
  - **Plugin signatures, sandbox and limits:** `PLUGINS_VERIFY_SIGNATURES`, `PLUGINS_ALLOW_UNSIGNED`, `PLUGINS_TRUSTED_KEYS_PATH`, `PLUGINS_SANDBOX_ENABLED`, `PLUGINS_NETWORK_ACCESS`, `PLUGINS_MAX_MEMORY`, `PLUGINS_MAX_CPU`, `PLUGINS_ALLOWED_REGISTRIES`, `PLUGINS_REGISTRY_TLS_VERIFY`, `PLUGINS_CHECKSUM_VERIFICATION`, `PLUGINS_MALWARE_SCANNING`. The settings that work are `OCI_PLUGINS_REQUIRE_SIGNATURE` (Enterprise Edition), `OCI_PLUGINS_PUBKEY_*` and `OCI_PLUGINS_ALLOWED_REGISTRIES`.

  The performance page also listed limits that did nothing, such as `GATEWAY_MAX_CONCURRENT_REQUESTS` (`MAX_INFLIGHT_REQUESTS` works), `GRPC_MAX_RECEIVE_MESSAGE_SIZE` (`GRPC_MAX_MESSAGE_SIZE` works), `HTTP_MAX_HEADER_SIZE` and `CACHE_MAX_MEMORY`.
- **The Microgateway does not restrict clients by IP address.** `ENABLE_IP_WHITELIST` and the allowed IPs of an App (`allowed_ips`, `mgw app create --allowed-ips`) are accepted, but no request is checked against them. If you rely on them, restrict access in your firewall or load balancer. The security page no longer describes them.
- **`JWT_SECRET`, `BCRYPT_COST`, `TOKEN_LENGTH` and `SESSION_TIMEOUT` have no effect on Microgateway tokens or hashes.** The security page no longer says that they do. A token expires only if it was created with an expiry (`mgw token create --expires=24h`).
- **The Microgateway does not read `MICROGATEWAY_ENCRYPTION_KEY`.** The security page told you to set it on the Microgateway, to a different value than `ENCRYPTION_KEY`. That was wrong: on an edge, `ENCRYPTION_KEY` must be the same as AI Studio's `MICROGATEWAY_ENCRYPTION_KEY`. The page also no longer describes a rotation with an old and a new key side by side, which `ENCRYPTION_KEY` does not support.
