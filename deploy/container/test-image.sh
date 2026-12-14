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

# Start the shipped gateway under the actual Compose UID, mounts and environment.
# An isolated project avoids touching any running watcher or database.
project=watcher-test-$$
export LUXMED_IMAGE="$image" LUXMED_MINIAPP_URL=https://miniapp.test LUXMED_BOT_ID=123 ADMIN_TELEGRAM_IDS=42
export LUXMED_WORKER_KEY="$(openssl rand -hex 32)" LUXMED_INTERNAL_KEY="$(openssl rand -hex 32)"
stack() {
  docker compose --env-file /dev/null -p "$project" -f docker-compose.yml -f compose.miniapp.yml "$@"
}
trap 'docker rm -fv "$cid" >/dev/null; stack down -v' EXIT
test "$(stack config --images | sort -u)" = "$image"
stack run --rm --no-deps -T miniapp-agent sh -ec '
  test "$(id -u)" = 65532 && test ! -r /app/data && test ! -w /opt/miniapp || exit 1
  test -z "$APP_MASTER_KEY$TELEGRAM_BOT_TOKEN$LUXMED_WEB_OIDC_CLIENT_SECRET$LUXMED_WEB_SESSION_KEY"
  miniapp &
  pid=$!
  for i in 1 2 3 4 5; do luxmed-healthcheck gateway && break; sleep 1; done
  luxmed-healthcheck gateway
  node -e "Promise.all([\"mini\",\"features/schedule.js\",\"vendor/core/rfb.js\"].map(async path => {
    const r = await fetch(\"http://127.0.0.1:8090/\" + path)
    if (!r.ok) throw Error(path)
  }))"
  kill -TERM "$pid"
  wait "$pid"
'
