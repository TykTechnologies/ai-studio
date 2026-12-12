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
  | `fast-uri` 3.1.9 (was 3.1.6) | GHSA-qw65-cvwx-89v3, GHSA-58mr-gqgx-xq4g (High), plus moderate and low advisories fixed in 3.1.9 |
  | `follow-redirects` 1.16.3 (was 1.16.0) | GHSA-q3jh-wrc6-jgq8, GHSA-8r9p-f939-6h3c, GHSA-mrwp-f3q8-3g9p (High) |

  The FIPS images move to the current `tykio/dhi-busybox:1.37-fips` base, with the fixed glibc (2.41-12+deb13u6, CVE-2026-136270) and OpenSSL 3.5.10. In the distroless images, glibc CVE-2026-136270 (GLIBC-SA-2026-0033) is registered as `not_affected` in `security/accepted-risks.json` until upstream publishes a fixed base: it is only exploitable through a setuid program, and the images run as the non-root uid 65532 and contain no setuid or setgid file.
