---
section: security
group: Dependencies
---
- **Go toolchain and dependencies updated for published advisories** (TAS-96). AI Studio, the Enterprise Edition and the Microgateway now build with Go 1.26.12. Release builds pin the `tykio/golang-cross` image by digest. Updated modules:

  | Fix | Advisory |
  |---|---|
  | Go 1.26.12 (`net/http`) | GO-2026-6859 |
  | `go.opentelemetry.io/otel`, `otel/sdk` and `otel/trace` 1.47.0, with the rest of the OpenTelemetry family moved together | GO-2026-6975, GO-2026-6974 |
  | `github.com/andybalholm/brotli` 1.2.7 | GO-2026-6888 |
  | `github.com/klauspost/compress` 1.20.2 | GO-2026-6865 |
  | `golang.org/x/net` 0.64.0 | GO-2026-7051, GO-2026-7052; CVE-2026-78661, CVE-2026-97045, reported by image scanners |
