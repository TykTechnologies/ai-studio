#!/bin/sh
# Starts Gemini CLI with the gateway. Written by Tyk AI Studio.
key=$('tyk-ai' 'token' '--agent' 'gemini-cli' '--studio' 'https://studio.example.com') || exit 1
if [ -z "$key" ]; then
  echo 'There is no key for the gateway. Sign in with tyk-ai login first.' >&2
  exit 1
fi
export GEMINI_API_KEY="$key"
export GEMINI_API_KEY_AUTH_MECHANISM='bearer'
export GEMINI_CLI_CUSTOM_HEADERS='X-Tyk-Project: ACME, X-Tyk-Agent-Type: gemini_cli'
export GOOGLE_GEMINI_BASE_URL='https://gw.example.com/llm/call/google'
exec gemini "$@"
