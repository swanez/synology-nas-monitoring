#!/usr/bin/env bash
# UI development: edit files in internal/web/static/ and refresh the browser.
#
#   scripts/dev.sh
#       Starts a local nasmon that reads the NAS's DSM API (credentials from
#       .env), and serves the UI from disk on http://127.0.0.1:8090.
#       Host charts (CPU, memory, network, disk I/O) show this computer.
#
#   NASMON_DEV_API=http://192.168.1.5:8080 scripts/dev.sh
#       Uses the nasmon already running on the NAS instead: all data, history
#       included, is the NAS's own. No .env needed.
#
# Optional: NAS_HOST (default 192.168.1.5), NASMON_DEV_LISTEN (default 127.0.0.1:8090),
# NASMON_DEV_DSM_URL (default http://$NAS_HOST:5000; e.g. https://192.168.1.5:5001 if DSM forces HTTPS).
set -euo pipefail
cd "$(dirname "$0")/.."

command -v go >/dev/null || { echo "Go is not installed: sudo dnf install golang" >&2; exit 1; }

tmp=$(mktemp -d)
backend=""
cleanup() {
	[[ -n "$backend" ]] && kill "$backend" 2>/dev/null && wait "$backend" 2>/dev/null
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

go build -o "$tmp/nasmon" ./cmd/nasmon

if [[ -z "${NASMON_DEV_API:-}" ]]; then
	[[ -f .env ]] || { echo "No .env: create one with DSM_USER and DSM_PASSWORD, or set NASMON_DEV_API" >&2; exit 1; }
	set -a
	# shellcheck disable=SC1091
	source .env
	set +a
	# .env's DSM_URL (if any) is written for the NAS itself (127.0.0.1); from here, go over the LAN.
	nas="${NAS_HOST:-192.168.1.5}"
	DSM_URL="${NASMON_DEV_DSM_URL:-http://$nas:5000}" DSM_INSECURE_TLS=true \
	NASMON_LISTEN=127.0.0.1:8091 NASMON_DB=./dev.db NASMON_NET_INCLUDE='^(en|wl|eth)' \
		"$tmp/nasmon" &
	backend=$!
	export NASMON_DEV_API=http://127.0.0.1:8091
	for _ in {1..20}; do # wait until the local nasmon answers
		curl -fs -o /dev/null "$NASMON_DEV_API/healthz" && break
		sleep 0.25
	done
fi

"$tmp/nasmon" dev
