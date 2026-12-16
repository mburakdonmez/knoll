#!/bin/sh
# Relay host: GET /api/v1/relay/info. Other modes: GET /healthz. KNOLL_HEALTH_URL overrides.
set -eu

port_of() {
	echo "${1##*:}"
}

if [ -n "${KNOLL_HEALTH_URL:-}" ]; then
	url="$KNOLL_HEALTH_URL"
elif case "$(echo "${KNOLL_RELAY_HOST:-false}" | tr '[:upper:]' '[:lower:]')" in true|1|on|yes) true ;; *) false ;; esac; then
	url="http://127.0.0.1:$(port_of "${KNOLL_RELAY_LISTEN:-0.0.0.0:7780}")/api/v1/relay/info"
else
	url="http://127.0.0.1:$(port_of "${KNOLL_LISTEN:-127.0.0.1:7777}")/healthz"
fi

exec wget -q -T 4 -O /dev/null "$url"
