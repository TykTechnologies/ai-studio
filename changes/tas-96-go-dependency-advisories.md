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

  The admin UI's lockfile moves three npm packages past High advisories, within their existing version ranges:

  | Fix | Advisory |
  |---|---|
  | `zod` 4.6.7 (was 4.6.5) | GHSA-mrhx-c7xc-m3w5 |
  | `fast-uri` 3.1.9 (was 3.1.6) | High; affects 3.0.0 to 3.1.8 |
  | `follow-redirects` 1.16.3 (was 1.16.0) | High; affects 1.16.0 to 1.16.1 |

  glibc CVE-2026-136270 (GLIBC-SA-2026-0033), which image scanners report in the distroless and FIPS base images, is registered as `not_affected` in `security/accepted-risks.json`. It is only exploitable through a setuid program; the images run as the non-root uid 65532 and contain no setuid or setgid file. The base image digests are bumped once upstream publishes a fixed glibc (2.36-9+deb12u15 or 2.41-12+deb13u6).
