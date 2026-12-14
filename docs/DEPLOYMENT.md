# Deployment

One image and one Compose service cover Telegram, the web dashboard and
the Mini App. The Go watcher runs as PID 1. It serves the UI and API,
checks appointments, refreshes portal sessions and handles bookings over
HTTP. Opening a sign-in viewer starts a temporary Node helper and sandboxed
Chromium. Closing the viewer saves that profile and stops both processes.

## First start

For an upgrade, [check the existing data](#upgrading) before starting.

1. Copy `.env.example` to `.env`. Generate `APP_MASTER_KEY` with
   `openssl rand -base64 32`. Keep the key stable and back it up separately.
2. For [local web and CLI](LOCAL_WEB.md) no other services are needed. For multi-user web access configure [OIDC and identities](WEB_AUTH.md).
3. For Telegram set `TELEGRAM_BOT_TOKEN` and `ADMIN_TELEGRAM_IDS`. The Mini App also needs a public HTTPS origin in `LUXMED_MINIAPP_URL`. To lock out the web dashboard use `WATCHER_WEB=disabled`.
4. Run `docker compose up -d --build` from the repository root.
   Check `docker compose ps` and `curl -fsS http://127.0.0.1:8080/healthz`
   with the default binding.

## Web and Mini App

Forward the HTTPS origin to the watcher, including WebSocket upgrades for
`/vnc`. Use `/app` for the browser and `/mini` for Telegram. The same listener
serves static files, `/api/dashboard/*`, the sign-in viewer at `/` and its
ticket exchange at `/api/session`. No frontend build is required.
See the [Telegram ingress example](../deploy/miniapp/README.md).

| Setting | Default | Purpose |
| --- | --- | --- |
| `LUXMED_MINIAPP_BIND` | `127.0.0.1` | Host address. Use a private interface for a remote reverse proxy. |
| `LUXMED_HEALTH_PORT` | `8080` | Host port for the whole service, including health checks and UI |
| `HEALTH_ADDR` | `:8080` | Listener in the container. Keep this value for the supplied port mapping. |
| `LUXMED_BROWSER_ACCOUNT_IDS` | `ADMIN_TELEGRAM_IDS` | Comma-separated profile keys. Include each web profile and assigned Telegram user. Assignment alone grants no login. |
| `LUXMED_PROFILE_DIR` | `/app/data/browser-profiles` in Docker | Private directory for browser sign-in state |
| `LUXMED_MINIAPP_LINK` | empty | Optional Telegram direct link to open a found time |

The compatibility command `docker compose -f docker-compose.yml -f compose.miniapp.yml up -d --build`
also starts one service. It requires the public origin and defaults the host
port to `19090` unless `LUXMED_HEALTH_PORT` is set. For a prebuilt release
with this overlay, export `LUXMED_IMAGE` as the full image reference pinned
by digest, run `docker pull "$LUXMED_IMAGE"`, then replace `--build` with
`--no-build`. Retain the previous digest for rollback.

Releases publish the full image. The optional `slim` target for legacy external
workers remains available via `docker build --target slim .`.

## Running from source

For built-in interactive sign-in, install Node 24 and the system libraries
required by Chromium. Run the following in the same shell you use to launch
Watcher from the repository root. The helper uses a temporary home directory,
so give it an explicit path to the installed browser.

```sh
export PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/luxmed-browsers"
(cd tools/browser-session && npm ci --ignore-scripts && node node_modules/playwright/cli.js install --only-shell chromium)
```

## Upgrading

This version migrates an idle v3 database to v4 automatically. After a crash, recover ownership with the old v3 binary and stop it cleanly first. Back up before starting the new binary. Roll back using the old binary with the pre-upgrade backup. [Migration details](PLACES.md#integration-and-upgrade).

Use the original project name for a versioned database. Stop the old watcher
before starting its replacement. Check the actual mounts with
`docker inspect` and back up the database, reconnect journal, profile state,
configuration and exact image references. Keep the matching encryption key.
Never run two engines against the same database or poll the same bot twice.

- The built-in layout uses `luxmed-watcher-data` at `/app/data` for SQLite,
  the journal and browser profiles. Keep this volume. For PostgreSQL retain
  `DATABASE_URL` and back up the database separately.
- The external shared layout uses `watcher-data` and `browser-profiles`.
  Switching Compose files does not move data. To switch to built-in mode,
  mount the existing watcher volume at `/app/data` and the matching profile
  volume at `/app/data/browser-profiles`, or restore offline copies there.
  Verify ownership by UID 10001, profile keys and permissions before starting.
  Use an offline copy if the old worker owns the volume under a different UID.
  Legacy dedicated Chrome profiles use a different format. Sign in again
  with a fresh profile for each user.
- Move dashboard and authentication settings from any old `.miniapp.env`
  to the watcher's `.env`. Keep the old host binding and port if needed.
  Remove `LUXMED_BOT_ID`, `LUXMED_INTERNAL_KEY` and gateway overrides.
  For built-in mode also remove external browser routes, worker URLs,
  shared mode and the worker key. Set `LUXMED_BROWSER_MODE=builtin`
  or leave it unset.
- Review `docker compose ps -a` for the intended project. Once all required
  services and mounts are accounted for, run
  `docker compose up -d --build --remove-orphans` to retire the former
  `miniapp-agent` and any replaced browser service. Never add `-v` to
  `docker compose down` when preserving data.
- Verify the dashboard, user, searches and sign-in state. For rollback stop
  the new service and restore the old images, configuration and matching data.

### Switching from a pre-Core deployment

The startup check rejects unversioned application data. Stop the old watcher
and keep its data, keys and images intact. Use a new Compose project name,
an empty SQLite path or PostgreSQL schema, and fresh browser profiles.
Reconnect accounts, recreate searches and grant any automatic booking
consent again. Reusing an unrelated profile can expose another user's session.

## Optional external browser

Only use a separate worker for deployments that need it. The shared worker
uses the slim watcher image and its own Chromium or Steel backend. Set
`LUXMED_MINIAPP_URL` and a private `LUXMED_WORKER_KEY` generated with
`openssl rand -hex 32`. Keep ports 8091 and 8092 inside the Compose network.

```sh
docker compose -f docker-compose.yml -f compose.miniapp.yml -f compose.browser.shared.yml up -d --build
```

Set `LUXMED_BROWSER_MODE=external` for explicitly configured worker endpoints.
The [legacy dedicated VNC setup](../tools/browser-session/README.md#single-account-docker-mvp)
uses `compose.browser.yml`. Mode `off` disables browser support and cannot
be combined with a dashboard origin.

## Operations

- `GET /healthz` checks database availability. `GET /healthz/adapters`
  reports adapter states. Restrict operational endpoints at the reverse proxy.
  A healthy database does not prove a live LuxMed session.
- The same Go process handles public routes and owns account data.
  Limit host access to the trusted proxy. Compose keeps the Chromium sandbox
  enabled with a seccomp profile, `no-new-privileges` and only `SYS_CHROOT`.
  Profile directories require mode 700 and state files mode 600.
- The temporary viewer communicates over a private Unix socket. It starts
  Chromium only after WebSocket upgrade. Ten minutes without input ends the
  session. The optional [Control API](../deploy/miniapp/README.md#private-api-and-claude-code)
  uses a separate private Unix socket.
- Stop with `docker compose stop` and allow time for any open profile to save.
  See [Core](CORE.md) for owner recovery after an unexpected stop.
