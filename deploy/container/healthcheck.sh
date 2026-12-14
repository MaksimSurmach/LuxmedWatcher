#!/bin/sh
# Container health probe for the watcher and, in builtin mode, the browser worker.
#
# Usage: luxmed-healthcheck [all|watcher|worker|gateway]
# Docker runs it with the container environment, so it derives every address
# from the same variables and defaults as the entrypoint.
set -u

# Prints a probe URL host for a listen address: wildcard listeners are probed on loopback.
probe_host() {
	case $1 in
	'' | 0.0.0.0 | '[::]' | '::') printf '127.0.0.1' ;;
	'[::1]' | '::1') printf '[::1]' ;;
	\[*) printf '%s' "$1" ;;
	*:*) printf '[%s]' "$1" ;;
	*) printf '%s' "$1" ;;
	esac
}

http_ok() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsS --noproxy '*' --max-time 3 -o /dev/null "$1" 2>/dev/null
	elif command -v wget >/dev/null 2>&1; then
		wget -q -T 3 -O /dev/null "$1" 2>/dev/null
	elif command -v node >/dev/null 2>&1; then
		node -e 'fetch(process.argv[1], { signal: AbortSignal.timeout(3000) }).then(r => process.exit(r.ok ? 0 : 1), () => process.exit(1))' "$1"
	else
		echo "luxmed-healthcheck: no HTTP client (curl, wget or node) available" >&2
		return 2
	fi
}

check_watcher() {
	addr=${HEALTH_ADDR:-:8080}
	port=${addr##*:}
	host=${addr%:*}
	[ "$host" = "$addr" ] && host=
	if ! http_ok "http://$(probe_host "$host"):$port/healthz"; then
		echo "luxmed-healthcheck: watcher /healthz on port $port is not healthy" >&2
		return 1
	fi
}

check_worker() {
	port=${LUXMED_BROWSER_API_PORT:-8091}
	if ! http_ok "http://$(probe_host "${LUXMED_BROWSER_LISTEN_HOST:-127.0.0.1}"):$port/healthz"; then
		echo "luxmed-healthcheck: browser worker /healthz on port $port is not healthy" >&2
		return 1
	fi
}

case ${1:-all} in
watcher) check_watcher ;;
worker) check_worker ;;
gateway) http_ok "http://127.0.0.1:8090/app" ;;
all)
	check_watcher || exit 1
	if [ "${LUXMED_BROWSER_MODE:-${LUXMED_MINIAPP_URL:+builtin}}" = builtin ]; then
		check_worker || exit 1
	fi
	;;
*)
	echo "usage: luxmed-healthcheck [all|watcher|worker|gateway]" >&2
	exit 2
	;;
esac
