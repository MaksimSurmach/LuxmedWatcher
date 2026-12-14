#!/bin/sh
# Exercise the exact interactive login, browser, UID and sandbox used by Compose.
set -eu
image=${1:?expected watcher image}
code=0
output=$(docker run --rm --user 0:0 "$image" 2>&1) || code=$?
test "$code" -eq 78
printf '%s\n' "$output" | grep -q 'refusing to run the watcher as root'
cid=$(docker create --security-opt no-new-privileges:true \
  --security-opt seccomp=./deploy/homelab/chromium-seccomp.json \
  --cap-drop ALL --cap-add SYS_CHROOT --shm-size 512m \
  -w /app/tools/browser-session --env TEST_BROWSER_CHANNEL= --entrypoint node "$image" --test)
trap 'docker rm -fv "$cid" >/dev/null' EXIT
for file in tools/browser-session/*.test.mjs tools/browser-session/direct-session.mjs tools/browser-session/worker-config.mjs tools/browser-session/steel-provider.mjs tools/browser-session/shared-server.mjs tools/browser-session/viewer-copy.mjs tools/browser-session/viewer.html; do
  docker cp "$file" "$cid:/app/tools/browser-session/"
done
docker start -a "$cid"
test "$(docker inspect --format '{{.State.ExitCode}}' "$cid")" -eq 0

# Use the same sandbox and bundled Playwright installation for the dashboard.
docker run --rm --security-opt no-new-privileges:true \
  --security-opt seccomp=./deploy/homelab/chromium-seccomp.json \
  --cap-drop ALL --cap-add SYS_CHROOT --shm-size 512m \
  -v "$PWD/tools/miniapp:/app/tools/browser-session/tools/miniapp:ro" \
  -v "$PWD/internal/i18n/web:/app/tools/browser-session/internal/i18n/web:ro" \
  -w /app/tools/browser-session --entrypoint node "$image" --test --test-concurrency=1 tools/miniapp/channels.test.mjs tools/miniapp/schedule.test.mjs

# The real entrypoint, no external network, no host env file or persisted DB.
app=$(docker run -d --network none --cap-drop ALL --security-opt no-new-privileges:true \
  -e HEALTH_ADDR=:18081 -e APP_MASTER_KEY="$(openssl rand -base64 32)" -e TELEGRAM_BOT_TOKEN=123:dummy \
  -e ADMIN_TELEGRAM_IDS=42 -e LUXMED_MINIAPP_URL=https://miniapp.test "$image")
trap 'docker rm -fv "$cid" "$app" >/dev/null' EXIT
for i in 1 2 3 4 5; do docker exec "$app" luxmed-healthcheck && break; sleep 1; done
docker exec "$app" luxmed-healthcheck
docker exec "$app" node -e '
  const fs = require("node:fs"), assert = require("node:assert/strict");
  assert.equal(fs.readFileSync("/proc/1/comm", "utf8").trim(), "luxmed-watcher");
  const sockets = ["tcp", "tcp6"].flatMap(f => fs.readFileSync("/proc/net/"+f, "utf8").split("\n"))
    .map(line => line.trim().split(/\s+/)).filter(row => row[3] === "0A");
  assert.deepEqual(sockets.map(row => parseInt(row[1].split(":")[1],16)), [18081]);
  const base = "http://127.0.0.1:18081/";
  (async () => {
    for (const path of ["mini","features/schedule.js","vendor/core/rfb.js"]) {
      assert.equal((await fetch(base+path)).status,200,path);
    }
    const res = await fetch(base+"api/dashboard/load", {method:"POST", headers:{origin:"https://miniapp.test","content-type":"application/json"},body:"{}"});
    assert.ok([401,403].includes(res.status), "unverified dashboard request: "+res.status);
    assert.equal((await fetch(base+"v1/status")).status,404);
  })()'
test "$(docker top "$app" -eo pid,comm | awk 'NR>1 {print $2}')" = "luxmed-watcher"
# Toggle all surfaces without starting a second engine or restarting PID 1.
ctl() { docker exec "$app" luxmed-watcher ctl "$@"; }
ctl telegram off >/dev/null
ctl mini off >/dev/null
ctl web off >/dev/null
ctl watches list >/dev/null
docker exec "$app" node -e '
  const assert = require("node:assert/strict");
  (async () => {
    for (const path of ["app", "mini"]) {
      assert.equal((await fetch("http://127.0.0.1:18081/"+path)).status,404);
    }
  })()'
ctl web on >/dev/null
ctl login >/dev/null
ctl telegram on >/dev/null
docker stop -t 25 "$app" >/dev/null
test "$(docker inspect --format '{{.State.ExitCode}}' "$app")" = 0
