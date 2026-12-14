#!/bin/sh
# Exercise the exact bundled worker, browser, UID and sandbox used by Compose.
set -eu
image=${1:?expected watcher image}
code=0
output=$(docker run --rm --user 0:0 "$image" 2>&1) || code=$?
test "$code" -eq 78
printf '%s\n' "$output" | grep -q 'refusing to run the watcher as root'
cid=$(docker create --security-opt no-new-privileges:true \
  --security-opt seccomp=./deploy/homelab/chromium-seccomp.json \
  --cap-drop ALL --cap-add SYS_CHROOT --shm-size 512m \
  -w /opt/luxmed-browser --env TEST_BROWSER_CHANNEL= --entrypoint node "$image" --test)
trap 'docker rm -fv "$cid" >/dev/null' EXIT
for file in tools/browser-session/*.test.mjs tools/browser-session/viewer-copy.mjs tools/browser-session/viewer.html; do
  docker cp "$file" "$cid:/opt/luxmed-browser/"
done
docker start -a "$cid"
test "$(docker inspect --format '{{.State.ExitCode}}' "$cid")" -eq 0

# Use the same sandbox and bundled Playwright installation for the dashboard.
docker run --rm --security-opt no-new-privileges:true \
  --security-opt seccomp=./deploy/homelab/chromium-seccomp.json \
  --cap-drop ALL --cap-add SYS_CHROOT --shm-size 512m \
  -v "$PWD/tools/miniapp:/opt/luxmed-browser/tools/miniapp:ro" \
  -v "$PWD/internal/i18n/web:/opt/luxmed-browser/internal/i18n/web:ro" \
  -w /opt/luxmed-browser --entrypoint node "$image" --test --test-concurrency=1 tools/miniapp/channels.test.mjs tools/miniapp/schedule.test.mjs
