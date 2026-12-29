#!/bin/bash
# Starts the recording proxy; the vendor keys stay in this process.
set -a; . "${VENDORS_ENV:?}"; set +a
exec "$OUT/capproxy" -addr "127.0.0.1:${PORT:-47921}" -vendors anthropic,openai,google,bedrock -token-file "$OUT/token" -out "$OUT/out/capture.jsonl" -raw "$OUT/out/raw.jsonl"
