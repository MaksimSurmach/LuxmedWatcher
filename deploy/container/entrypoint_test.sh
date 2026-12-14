#!/bin/sh
# Tests the container supervisor with fake watcher and worker processes.
#
# Usage: deploy/container/entrypoint_test.sh
# Needs node and curl or wget. TEST_SHELL selects the shell that runs the
# entrypoint (default sh), e.g. TEST_SHELL=dash or TEST_SHELL="busybox sh".
set -u

here=$(cd "$(dirname "$0")" && pwd)
entry=$here/entrypoint.sh
shell=${TEST_SHELL:-sh}
port=$((20000 + $$ % 20000))
failures=0
T=

# Executable copies, independent of the file modes in the checkout.
bin=$(mktemp -d "${TMPDIR:-/tmp}/luxmed-entrypoint-bin.XXXXXX")
cp "$here/testdata/fake-watcher.sh" "$bin/fake-watcher"
cp "$here/healthcheck.sh" "$bin/luxmed-healthcheck"
chmod 755 "$bin/fake-watcher" "$bin/luxmed-healthcheck"
trap 'rm -rf "$bin"' EXIT

fail() {
	echo "FAIL [$case_name]: $*" >&2
	failures=$((failures + 1))
	if [ -n "$T" ]; then
		echo "--- supervisor output" >&2
		cat "$T/out" >&2 2>/dev/null
		echo "--- events" >&2
		cat "$T/events" >&2 2>/dev/null
	fi
}

# Waits up to $2 tenths of a second (default 100) for the shell condition $1.
wait_for() {
	i=0
	while ! eval "$1"; do
		i=$((i + 1))
		[ "$i" -ge "${2:-100}" ] && return 1
		sleep 0.1
	done
}

field() { sed -n "s/^$2=//p" "$T/$1.env" 2>/dev/null; }

# Starts the entrypoint with a clean environment plus the given VAR=value pairs.
# Arguments after `--` go to the entrypoint.
start() {
	case_name=$1
	shift
	T=$(mktemp -d "${TMPDIR:-/tmp}/luxmed-entrypoint.XXXXXX")
	port=$((port + 2))
	vars=
	while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
		vars="$vars $(printf '%s' "$1" | sed "s/'/'\\\\''/g; s/^/'/; s/\$/'/")"
		shift
	done
	[ "${1:-}" = -- ] && shift
	# shellcheck disable=SC2086 # $shell may carry arguments, e.g. "busybox sh".
	eval "env -i PATH=\"\$PATH\" HOME=\"\$T\" FAKE_DIR=\"\$T\" \
		LUXMED_WATCHER_BIN=\"\$bin/fake-watcher\" \
		LUXMED_BROWSER_CMD=\"node \$here/testdata/fake-worker.mjs\" \
		LUXMED_HEALTHCHECK_BIN=\"\$bin/luxmed-healthcheck\" \
		LUXMED_BROWSER_API_PORT=$port LUXMED_BROWSER_VIEWER_PORT=$((port + 1)) \
		LUXMED_BROWSER_MODE=builtin LUXMED_PROFILE_DIR=\"\$T/profiles\" LUXMED_STOP_GRACE_SECONDS=3 \
		$vars node \"\$here/testdata/launch.mjs\" \"\$T/pid\" \"\$T/code\" $shell \"\$entry\" \"\$@\"" \
		>"$T/out" 2>&1 &
	wait_for '[ -s "$T/pid" ]' || fail "supervisor did not start"
	sup=$(cat "$T/pid" 2>/dev/null)
}

started() { wait_for '[ -s "$T/watcher.env" ] && [ -s "$T/worker.env" ]' || fail "children did not start"; }

# Expects the supervisor to exit with $1 within $2 tenths of a second.
expect_exit() {
	if ! wait_for '[ -s "$T/code" ]' "${2:-100}"; then
		fail "supervisor still running"
		kill -KILL "$sup" 2>/dev/null
		return
	fi
	code=$(cat "$T/code")
	[ "$code" = "$1" ] || fail "exit code $code, want $1"
}

no_orphans() {
	for child in watcher worker; do
		pid=$(field "$child" pid)
		[ -z "$pid" ] && continue
		wait_for "! kill -0 $pid 2>/dev/null" 20 || {
			fail "$child (pid $pid) outlived the supervisor"
			kill -KILL "$pid" 2>/dev/null
		}
	done
}

has_event() { grep -qx "$1" "$T/events" 2>/dev/null || fail "missing event: $1"; }

finish_case() {
	no_orphans
	rm -rf "$T"
	T=
}

hex64() { printf '%s' "$1" | grep -Eqx '[0-9a-f]{64}'; }

# --- SIGTERM reaches both children, generated key is shared, worker listens privately.
start sigterm TELEGRAM_BOT_TOKEN=bot-token APP_MASTER_KEY=master -- luxmed-watcher --flag
started
key=$(field watcher key)
hex64 "$key" || fail "watcher key is not 32-byte hex: $key"
[ "$(field worker key)" = "$key" ] || fail "worker and watcher keys differ"
[ "$(field worker host)" = 127.0.0.1 ] || fail "worker listens on $(field worker host), want 127.0.0.1"
[ "$(field watcher args)" = --flag ] || fail "watcher args: $(field watcher args)"
[ "$(field watcher token)" = bot-token ] || fail "watcher lost TELEGRAM_BOT_TOKEN"
[ -z "$(field worker token)$(field worker master)" ] || fail "worker received watcher secrets"
[ -z "$(field watcher shared)" ] || fail "shared routing enabled without the Mini App"
[ "$(field worker viewer_origin)" = http://localhost:18769 ] || fail "viewer origin: $(field worker viewer_origin)"
[ "$(stat -c %a "$T/profiles" 2>/dev/null || stat -f %Lp "$T/profiles")" = 700 ] || fail "profile directory is not private"
first_key=$key
kill -TERM "$sup"
expect_exit 0
has_event "watcher TERM"
has_event "worker TERM"
finish_case

# --- SIGINT stops both children with SIGTERM; a new container gets a new key.
start sigint -- luxmed-watcher
started
[ "$(field watcher key)" != "$first_key" ] || fail "worker key was reused across containers"
kill -INT "$sup"
expect_exit 0
has_event "watcher TERM"
has_event "worker TERM"
finish_case

# --- Shared routing with the Mini App uses private loopback endpoints.
start miniapp LUXMED_BROWSER_MODE= LUXMED_MINIAPP_URL=https://app.example -- luxmed-watcher
started
[ "$(field watcher shared)" = 1 ] || fail "shared routing not enabled"
[ "$(field watcher api)" = "http://127.0.0.1:$port" ] || fail "api url: $(field watcher api)"
[ "$(field watcher viewer)" = "http://127.0.0.1:$((port + 1))/vnc" ] || fail "viewer url: $(field watcher viewer)"
kill -TERM "$sup"
expect_exit 0
finish_case

# --- Explicit routing settings win.
start explicit LUXMED_MINIAPP_URL=https://app.example LUXMED_BROWSER_SHARED=0 LUXMED_VIEWER_URL=https://viewer.example -- luxmed-watcher
started
[ "$(field watcher shared)" = 0 ] || fail "LUXMED_BROWSER_SHARED=0 was overridden"
[ -z "$(field watcher api)" ] || fail "api url set without shared routing"
[ "$(field worker viewer_origin)" = https://viewer.example ] || fail "viewer origin overridden"
kill -TERM "$sup"
expect_exit 0
finish_case

# --- A watcher failure stops the worker and becomes the exit code.
start watcher-exit FAKE_WATCHER_EXIT_AFTER=1 FAKE_WATCHER_EXIT_CODE=3 -- luxmed-watcher
expect_exit 3
has_event "watcher exit"
has_event "worker TERM"
finish_case

# --- A worker failure stops the watcher and becomes the exit code.
start worker-exit FAKE_WORKER_EXIT_AFTER=3 FAKE_WORKER_EXIT_CODE=5 -- luxmed-watcher
started
expect_exit 5
has_event "worker exit"
has_event "watcher TERM"
finish_case

# --- A child that ignores SIGTERM is killed after the grace period (128 + SIGKILL).
start grace FAKE_WATCHER_IGNORE_TERM=1 LUXMED_STOP_GRACE_SECONDS=1 -- luxmed-watcher
started
kill -TERM "$sup"
expect_exit 137 60
has_event "watcher TERM"
grep -q 'did not stop within 1s, killing it' "$T/out" || fail "no kill after grace period"
finish_case

# --- The watcher does not start if the worker never becomes healthy.
start not-ready FAKE_WORKER_NO_LISTEN=1 LUXMED_BROWSER_READY_TIMEOUT=1 -- luxmed-watcher
expect_exit 1 80
[ ! -e "$T/watcher.env" ] || fail "watcher started before the worker was healthy"
has_event "worker TERM"
finish_case

# --- A non-loopback listener needs a fixed key.
start open-no-key LUXMED_BROWSER_LISTEN_HOST=0.0.0.0 -- luxmed-watcher
expect_exit 78
grep -q 'set a fixed 32-byte hex LUXMED_WORKER_KEY' "$T/out" || fail "missing worker key error"
[ ! -e "$T/worker.env" ] || fail "worker started without a key"
finish_case

fixed=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
start open-fixed-key LUXMED_BROWSER_LISTEN_HOST=0.0.0.0 LUXMED_WORKER_KEY=$fixed -- luxmed-watcher
started
[ "$(field worker key)$(field watcher key)" = "$fixed$fixed" ] || fail "fixed key not passed through"
[ "$(field worker host)" = 0.0.0.0 ] || fail "listen host not passed through"
kill -TERM "$sup"
expect_exit 0
finish_case

# --- Other commands run directly; external and off modes run only the watcher.
start passthrough -- echo direct-command
expect_exit 0
grep -qx direct-command "$T/out" || fail "command was not executed"
finish_case

start telegram-only LUXMED_BROWSER_MODE= LUXMED_BROWSER_CMD=/missing FAKE_WATCHER_EXIT_AFTER=0 -- luxmed-watcher
expect_exit 0
[ ! -e "$T/worker.env" ] || fail "started an unreachable worker"
finish_case

start external LUXMED_BROWSER_MODE=external LUXMED_BROWSER_SHARED=1 FAKE_WATCHER_EXIT_AFTER=0 FAKE_WATCHER_EXIT_CODE=4 -- luxmed-watcher
expect_exit 4
[ ! -e "$T/worker.env" ] || fail "external mode started the worker"
[ "$(field watcher shared)" = 1 ] || fail "external mode changed routing"
finish_case

start off LUXMED_BROWSER_MODE=off LUXMED_BROWSER_SHARED=1 LUXMED_BROWSER_API_URL=http://browser:8091 FAKE_WATCHER_EXIT_AFTER=0 -- luxmed-watcher
expect_exit 0
[ ! -e "$T/worker.env" ] || fail "off mode started the worker"
[ -z "$(field watcher shared)$(field watcher api)" ] || fail "off mode kept browser routing"
finish_case

start flags LUXMED_BROWSER_MODE=off FAKE_WATCHER_EXIT_AFTER=0 -- --verbose
expect_exit 0
[ "$(field watcher args)" = --verbose ] || fail "leading flags did not reach the watcher: $(field watcher args)"
finish_case

start bad-mode LUXMED_BROWSER_MODE=sidecar -- luxmed-watcher
expect_exit 78
finish_case

start no-browser LUXMED_BROWSER_CMD=/nonexistent/node -- luxmed-watcher
expect_exit 78
grep -q 'no built-in browser' "$T/out" || fail "missing no-browser error"
finish_case

# Root refusal is tested in the real image. BusyBox resolves its built-in
# id applet before PATH, so an id shim cannot simulate another UID here.

if [ "$failures" -ne 0 ]; then
	echo "entrypoint tests: $failures failure(s)" >&2
	exit 1
fi
echo "entrypoint tests: ok ($shell)"
