#!/bin/sh
# Creates dev/.env and dev/.env.gateway from their templates on first run,
# with freshly generated, distinct values for the keys and tokens the
# templates ship (TYK_AI_SECRET_KEY, MICROGATEWAY_ENCRYPTION_KEY,
# GRPC_AUTH_TOKEN), and the edge's matching ENCRYPTION_KEY and
# EDGE_AUTH_TOKEN taken from dev/.env. Existing files are never overwritten.
#
# Usage: dev/init-env.sh [--gateway]   (run from the repository root)
set -eu

cd "$(dirname "$0")"

gen() { openssl rand -hex 16; }

# set_value FILE KEY VALUE: replace the KEY= line in FILE.
set_value() {
	tmp="$1.tmp.$$"
	awk -v k="$2" -v v="$3" 'index($0, k "=") == 1 { print k "=" v; next } { print }' "$1" > "$tmp"
	mv "$tmp" "$1"
}

# get_value FILE KEY: the value of the KEY= line in FILE.
get_value() {
	awk -v k="$2" 'index($0, k "=") == 1 { sub(/^[^=]*=/, ""); print; exit }' "$1"
}

if [ ! -f .env ]; then
	cp .env.dev .env
	set_value .env TYK_AI_SECRET_KEY "$(gen)"
	set_value .env MICROGATEWAY_ENCRYPTION_KEY "$(gen)"
	set_value .env GRPC_AUTH_TOKEN "$(gen)"
	echo "📝 Created dev/.env from template, with generated keys and tokens"
	echo "   Edit dev/.env to add your API keys"
fi

if [ "${1:-}" = "--gateway" ] && [ ! -f .env.gateway ]; then
	cp .env.gateway.dev .env.gateway
	# The edge must use AI Studio's encryption key and token.
	set_value .env.gateway ENCRYPTION_KEY "$(get_value .env MICROGATEWAY_ENCRYPTION_KEY)"
	set_value .env.gateway EDGE_AUTH_TOKEN "$(get_value .env GRPC_AUTH_TOKEN)"
	echo "📝 Created dev/.env.gateway from template, matching dev/.env"
fi
