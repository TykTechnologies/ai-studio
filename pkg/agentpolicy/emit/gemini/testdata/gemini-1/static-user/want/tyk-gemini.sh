#!/bin/sh
# Starts Gemini CLI with the gateway. Written by Tyk AI Studio.
key=${TYK_API_KEY:-}
if [ -z "$key" ]; then
  echo 'Set the environment variable TYK_API_KEY to your key for the gateway.' >&2
  exit 1
fi
export GEMINI_API_KEY="$key"
export GEMINI_API_KEY_AUTH_MECHANISM='bearer'
export GOOGLE_GEMINI_BASE_URL='https://gw.example.com/llm/call/google'
export OTEL_NODE_RESOURCE_DETECTORS='env,host,os'
exec gemini "$@"
