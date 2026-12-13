#!/bin/sh
# Exercise the exact bundled worker, browser, UID and sandbox used by Compose.
set -eu
image=${1:?expected watcher image}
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
