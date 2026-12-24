#!/usr/bin/env bash
# Post-build hook of ci/goreleaser/goreleaser-tyk-ai.yml: sign-tyk-ai.sh <os> <binary>
#
# Windows: signs the binary with osslsigncode.
#   WINDOWS_SIGN_PFX       base64 of the certificate and its key (PKCS #12)
#   WINDOWS_SIGN_PASSWORD  its password
# macOS: only checks the settings; goreleaser signs and notarizes afterwards.
#   MACOS_SIGN_P12         base64 of the Developer ID Application certificate and its key
#   MACOS_SIGN_PASSWORD    its password
#   MACOS_NOTARY_ISSUER_ID, MACOS_NOTARY_KEY_ID, MACOS_NOTARY_KEY (base64 .p8)
#                          App Store Connect API key for notarization
#
# With none of a system's variables set the binary stays unsigned, and the
# output says so. With only some of them set, or when signing fails, the build
# fails: a release must not lose its signature unnoticed.
set -euo pipefail

os=$1
binary=$2

# configured <system> <variable>...: true if all are set, false if none is.
configured() {
  local system=$1 name missing=() found=0
  shift
  for name in "$@"; do
    if [ -n "${!name:-}" ]; then found=1; else missing+=("$name"); fi
  done
  if [ "$found" = 0 ]; then
    echo "NOT SIGNED: $binary ($system: no certificate is set, see ci/bin/sign-tyk-ai.sh)"
    return 1
  fi
  if [ "${#missing[@]}" -gt 0 ]; then
    echo "$system signing is only partly set up, missing: ${missing[*]}" >&2
    exit 1
  fi
}

case "$os" in
  darwin)
    if configured macOS MACOS_SIGN_P12 MACOS_SIGN_PASSWORD \
      MACOS_NOTARY_ISSUER_ID MACOS_NOTARY_KEY_ID MACOS_NOTARY_KEY; then
      echo "goreleaser signs and notarizes $binary next"
    fi
    ;;
  windows)
    configured Windows WINDOWS_SIGN_PFX WINDOWS_SIGN_PASSWORD || exit 0
    command -v osslsigncode >/dev/null || { echo "osslsigncode is not installed" >&2; exit 1; }
    umask 077
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    printf '%s' "$WINDOWS_SIGN_PFX" | base64 -d > "$tmp/cert.pfx"
    printf '%s' "$WINDOWS_SIGN_PASSWORD" > "$tmp/password"
    osslsigncode sign -pkcs12 "$tmp/cert.pfx" -readpass "$tmp/password" -h sha256 \
      -n tyk-ai -i https://tyk.io -ts "${WINDOWS_TIMESTAMP_URL:-http://timestamp.digicert.com}" \
      -in "$binary" -out "$tmp/signed.exe"
    cat "$tmp/signed.exe" > "$binary"
    echo "signed: $binary"
    ;;
esac
