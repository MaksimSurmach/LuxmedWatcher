#!/bin/sh
set -eu
cd "$(dirname "$0")"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
export PATH="$dir:$PATH"
printf '#!/bin/sh\necho "$TEST_UID"\n' > "$dir/id"
chmod +x "$dir/id"
rc=0
TEST_UID=0 ${TEST_SHELL:-sh} entrypoint.sh true 2>/dev/null || rc=$?
test "$rc" = 78
TEST_UID=10001 ${TEST_SHELL:-sh} entrypoint.sh sh -c 'echo $$; umask; echo "$1"' sh "one argument" > "$dir/result" &
pid=$!
wait "$pid"
test "$(head -1 "$dir/result")" = "$pid"
grep -Eq '^0?077$' "$dir/result"
grep -qx 'one argument' "$dir/result"
