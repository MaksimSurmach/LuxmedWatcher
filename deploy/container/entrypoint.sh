#!/bin/sh
# Container entrypoint for luxmed-watcher.
#
# LUXMED_BROWSER_MODE selects how the watcher reaches a browser:
#   builtin   start the bundled Chromium worker next to the watcher (default with Mini App)
#   external  run only the watcher; LUXMED_BROWSER_* point at a separate worker (slim default)
#   off       run only the watcher with the shared-browser routing variables cleared
#
# In builtin mode this script supervises both processes: it starts the worker,
# waits for its /healthz, then starts the watcher. SIGTERM or SIGINT stops both
# with SIGTERM. When either process exits, the other is stopped too and the
# script exits with the code of the process that ended first. tini (PID 1)
# reaps anything left behind.
#
# Commands other than the watcher (for example `luxmed-mcp` or `sh`) run as given.
set -u

log() { printf 'luxmed-entrypoint: %s\n' "$*" >&2; }
die() {
	log "$*"
	exit 78
}

watcher_bin=${LUXMED_WATCHER_BIN:-luxmed-watcher}
browser_cmd=${LUXMED_BROWSER_CMD:-node /opt/luxmed-browser/shared-server.mjs}
healthcheck_bin=${LUXMED_HEALTHCHECK_BIN:-luxmed-healthcheck}
grace=${LUXMED_STOP_GRACE_SECONDS:-30}
ready_timeout=${LUXMED_BROWSER_READY_TIMEOUT:-60}

case $grace$ready_timeout in *[!0-9]*) die "LUXMED_STOP_GRACE_SECONDS and LUXMED_BROWSER_READY_TIMEOUT must be whole seconds" ;; esac

[ "$#" -eq 0 ] && set -- luxmed-watcher
case $1 in
luxmed-watcher | "$watcher_bin") shift ;;
-*) ;; # flags for the watcher, as with the old `ENTRYPOINT ["luxmed-watcher"]`
*) exec "$@" ;;
esac

if [ "$(id -u)" = 0 ] && [ "${LUXMED_ALLOW_ROOT:-0}" != 1 ]; then
	die "refusing to run the watcher as root; run the container as a non-root user (the image default is uid 10001) or set LUXMED_ALLOW_ROOT=1"
fi

# Without a gateway there is no route to a bundled worker.
mode=${LUXMED_BROWSER_MODE:-${LUXMED_MINIAPP_URL:+builtin}}
case $mode in
builtin) ;;
'' | external) exec "$watcher_bin" "$@" ;;
off)
	unset LUXMED_BROWSER_SHARED LUXMED_BROWSER_API_URL LUXMED_BROWSER_VIEWER_URL LUXMED_BROWSER_ROUTES
	exec "$watcher_bin" "$@"
	;;
*) die "LUXMED_BROWSER_MODE must be builtin, external or off" ;;
esac

# ---- builtin mode: configuration ----

if ! command -v "${browser_cmd%% *}" >/dev/null 2>&1; then
	die "this image has no built-in browser (${browser_cmd%% *} not found); use the full image or set LUXMED_BROWSER_MODE=external or off"
fi

export LUXMED_BROWSER_LISTEN_HOST="${LUXMED_BROWSER_LISTEN_HOST:-127.0.0.1}"
export LUXMED_BROWSER_API_PORT="${LUXMED_BROWSER_API_PORT:-8091}"
export LUXMED_BROWSER_VIEWER_PORT="${LUXMED_BROWSER_VIEWER_PORT:-8092}"
export LUXMED_PROFILE_DIR="${LUXMED_PROFILE_DIR:-/app/data/browser-profiles}"
export LUXMED_VIEWER_URL="${LUXMED_VIEWER_URL:-http://localhost:18769}"

case $LUXMED_BROWSER_LISTEN_HOST in
127.* | ::1 | localhost) private_listener=1 ;;
*) private_listener=0 ;;
esac

if [ -z "${LUXMED_WORKER_KEY:-}" ]; then
	if [ "$private_listener" != 1 ]; then
		die "LUXMED_BROWSER_LISTEN_HOST=$LUXMED_BROWSER_LISTEN_HOST lets other containers reach the browser worker; set a fixed 32-byte hex LUXMED_WORKER_KEY shared with the Mini App gateway"
	fi
	LUXMED_WORKER_KEY=$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')
	[ "${#LUXMED_WORKER_KEY}" -eq 64 ] || die "cannot generate a browser worker key"
	export LUXMED_WORKER_KEY
	log "generated a per-container browser worker key"
fi

# Shared routing needs the Mini App; without it the watcher would refuse to start.
if [ -z "${LUXMED_BROWSER_SHARED:-}" ]; then
	if [ -n "${LUXMED_MINIAPP_URL:-}" ] && [ -z "${LUXMED_BROWSER_ROUTES:-}" ]; then
		export LUXMED_BROWSER_SHARED=1
	else
		log "explicit builtin mode without shared routing"
	fi
fi
if [ "${LUXMED_BROWSER_SHARED:-}" = 1 ]; then
	export LUXMED_BROWSER_API_URL="${LUXMED_BROWSER_API_URL:-http://127.0.0.1:$LUXMED_BROWSER_API_PORT}"
	export LUXMED_BROWSER_VIEWER_URL="${LUXMED_BROWSER_VIEWER_URL:-http://127.0.0.1:$LUXMED_BROWSER_VIEWER_PORT/vnc}"
fi

umask 077
if ! { mkdir -p "$LUXMED_PROFILE_DIR" && chmod 700 "$LUXMED_PROFILE_DIR"; }; then
	die "cannot prepare the private browser profile directory $LUXMED_PROFILE_DIR (it must be writable by uid $(id -u))"
fi

# ---- builtin mode: supervision ----

worker_pid=
watcher_pid=
nap_pid=
stop_signal=

on_signal() {
	[ -n "$stop_signal" ] || log "received SIG$1, stopping"
	stop_signal=$1
	[ -n "$nap_pid" ] && kill "$nap_pid" 2>/dev/null
}
trap 'on_signal TERM' TERM
trap 'on_signal INT' INT
trap 'on_signal HUP' HUP

alive() { [ -n "$1" ] && kill -0 "$1" 2>/dev/null; }

# An interruptible sleep: a trapped signal ends `wait` immediately.
nap() {
	sleep "$1" &
	nap_pid=$!
	wait "$nap_pid" 2>/dev/null
	kill "$nap_pid" 2>/dev/null
	wait "$nap_pid" 2>/dev/null
	nap_pid=
}

# Stops both children and exits with $1.
finish() {
	code=$1
	trap '' TERM INT HUP
	for pid in $watcher_pid $worker_pid; do
		kill -TERM "$pid" 2>/dev/null
	done
	waited=0
	while alive "$watcher_pid" || alive "$worker_pid"; do
		if [ "$waited" -ge "$grace" ]; then
			for pid in $watcher_pid $worker_pid; do
				alive "$pid" && log "process $pid did not stop within ${grace}s, killing it" && kill -KILL "$pid" 2>/dev/null
			done
			break
		fi
		sleep 1
		waited=$((waited + 1))
	done
	for pid in $watcher_pid $worker_pid; do
		wait "$pid" 2>/dev/null
		status=$?
		# On an operator stop, report the first failure of a child during shutdown.
		[ "$code" -eq 0 ] && [ "$status" -ne 0 ] && [ "$status" -ne 143 ] && code=$status
	done
	exit "$code"
}

# Records how a child ended and exits after stopping the other one.
child_exited() {
	wait "$2"
	status=$?
	if [ "$1" = worker ]; then
		worker_pid=
		# The worker never exits on its own, so treat even status 0 as a failure.
		[ "$status" -eq 0 ] && status=1
	else
		watcher_pid=
	fi
	log "$1 exited with status $status, stopping"
	finish "$status"
}

# Start the worker without watcher secrets in its environment.
set -f
# shellcheck disable=SC2086 # LUXMED_BROWSER_CMD is a command line split on spaces.
env -u TELEGRAM_BOT_TOKEN -u APP_MASTER_KEY -u DATABASE_URL -u LUXMED_INTERNAL_KEY \
	-u WATCHER_WEBHOOK_KEY -u WATCHER_WEBHOOK_URL -u WATCHER_IDENTITIES -u LUXMED_WEB_OIDC_CLIENT_SECRET_FILE \
	-u LUXMED_CONTROL_KEY -u LUXMED_WEB_OIDC_CLIENT_SECRET -u LUXMED_WEB_SESSION_KEY \
	$browser_cmd &
worker_pid=$!
set +f
log "started browser worker (pid $worker_pid), listening on $LUXMED_BROWSER_LISTEN_HOST"

waited=0
until "$healthcheck_bin" worker 2>/dev/null; do
	[ -n "$stop_signal" ] && finish 0
	alive "$worker_pid" || child_exited worker "$worker_pid"
	if [ "$waited" -ge "$ready_timeout" ]; then
		log "browser worker did not become healthy within ${ready_timeout}s"
		finish 1
	fi
	nap 1
	waited=$((waited + 1))
done
[ -n "$stop_signal" ] && finish 0

"$watcher_bin" "$@" &
watcher_pid=$!
log "started watcher (pid $watcher_pid)"

while :; do
	[ -n "$stop_signal" ] && finish 0
	alive "$watcher_pid" || child_exited watcher "$watcher_pid"
	alive "$worker_pid" || child_exited worker "$worker_pid"
	nap 1
done
