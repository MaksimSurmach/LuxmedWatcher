#!/bin/sh
# Stands in for luxmed-watcher in entrypoint_test.sh.
d=$FAKE_DIR
{
	echo "pid=$$"
	echo "key=${LUXMED_WORKER_KEY:-}"
	echo "shared=${LUXMED_BROWSER_SHARED:-}"
	echo "api=${LUXMED_BROWSER_API_URL:-}"
	echo "viewer=${LUXMED_BROWSER_VIEWER_URL:-}"
	echo "viewer_origin=${LUXMED_VIEWER_URL:-}"
	echo "token=${TELEGRAM_BOT_TOKEN:-}"
	echo "args=$*"
} >"$d/watcher.env.tmp"
mv "$d/watcher.env.tmp" "$d/watcher.env"
echo "watcher started" >>"$d/events"

sleeper=
on_term() {
	echo "watcher TERM" >>"$d/events"
	[ "${FAKE_WATCHER_IGNORE_TERM:-}" = 1 ] && return
	[ -n "$sleeper" ] && kill "$sleeper" 2>/dev/null
	exit 0
}
trap on_term TERM

if [ -n "${FAKE_WATCHER_EXIT_AFTER:-}" ]; then
	sleep "$FAKE_WATCHER_EXIT_AFTER"
	echo "watcher exit" >>"$d/events"
	exit "${FAKE_WATCHER_EXIT_CODE:-0}"
fi
while :; do
	sleep 1 &
	sleeper=$!
	wait "$sleeper"
done
