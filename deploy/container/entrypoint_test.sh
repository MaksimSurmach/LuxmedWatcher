#!/bin/sh
set -eu
cd "$(dirname "$0")"
# BusyBox may resolve id internally. Exercise the actual user, as in Docker.
if [ "$(id -u)" = 0 ]; then
  rc=0
  ${TEST_SHELL:-sh} entrypoint.sh true 2>/dev/null || rc=$?
  test "$rc" = 78
  exit
fi
result=$(mktemp)
trap 'rm -f "$result"' EXIT
${TEST_SHELL:-sh} entrypoint.sh sh -c 'echo $$; umask; echo "$1"' sh "one argument" > "$result" &
pid=$!
wait "$pid"
test "$(head -1 "$result")" = "$pid"
grep -Eq '^0?077$' "$result"
grep -qx 'one argument' "$result"
