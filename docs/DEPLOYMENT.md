# Deployment

The default image includes the Go watcher, MCP, the web gateway and Chromium.
Compose builds it once. Pick a layout based on which clients need access.

| Clients | Containers | What runs |
| --- | --- | --- |
| Telegram bot only | 1 | Watcher and bot. The unused browser worker stays off. |
| Web, Mini App or both | 2 | Watcher with the built-in worker, plus the same image running `miniapp` |
| Separate browser (optional) | 3 | Watcher and gateway share the slim image. A separate worker owns its profiles. |

The full image bundles Node 24 and Playwright's Chromium headless shell.
`--target slim` (release tags `*-slim`) keeps all three Go commands and UI files
on Alpine without Node or Chromium. Both targets use `tini` and
`luxmed-entrypoint`. The watcher runs as uid/gid 10001 and owns `/app/data`.

## Modes

### Bot only

```sh
cp .env.example .env   # fill in APP_MASTER_KEY and Telegram settings
docker compose up -d --build
```

With no Mini App origin, the full image starts the watcher directly.
Explicit `LUXMED_BROWSER_MODE` settings take precedence. Set it to `builtin`
if a custom deployment relies on the bundled worker without the gateway.

### Built-in browser

The entrypoint starts the worker (`node /opt/luxmed-browser/shared-server.mjs`)
on `127.0.0.1:8091` (API) and `127.0.0.1:8092` (viewer), waits up to
`LUXMED_BROWSER_READY_TIMEOUT` seconds for its `/healthz`, then starts the
watcher. The worker is reachable only inside the container. Without a fixed
`LUXMED_WORKER_KEY` the entrypoint generates a random key per container start.

The watcher routes accounts to the shared worker (`LUXMED_BROWSER_SHARED=1`,
`LUXMED_BROWSER_API_URL=http://127.0.0.1:8091`,
`LUXMED_BROWSER_VIEWER_URL=http://127.0.0.1:8092/vnc`) automatically when
`LUXMED_MINIAPP_URL` is set and `LUXMED_BROWSER_ROUTES` is not, because the
watcher currently accepts shared routing only together with the Mini App. Set
`LUXMED_BROWSER_SHARED` explicitly to override this. Browser accounts are the
numeric profile keys in `LUXMED_BROWSER_ACCOUNT_IDS` (falls back to
`ADMIN_TELEGRAM_IDS`).

### With the Mini App / web gateway

```sh
docker compose -f docker-compose.yml -f compose.miniapp.yml up -d --build
```

For a local build, both services use the project image. For a prebuilt
release, set `LUXMED_IMAGE` to the complete image reference including its
digest, pull it with `docker pull "$LUXMED_IMAGE"`, then replace `--build`
with `--no-build`. Roll back both services using the previous digest.
The earlier standalone `tools/miniapp/Dockerfile` is retired.

Forward the HTTPS origin, including WebSocket upgrades, to port 19090 on
loopback (gateway port 8090). Use `/app` for the browser and `/mini` for
Telegram. Keep the dashboard API and worker ports private. The gateway runs
as UID 65532 with a read-only filesystem, no database volume, no bot token
and no OIDC client or session secret. It serves an allowlist from
`/opt/miniapp`. The UI needs no build step or separate Node server.

Before changing an existing deployment, check the volume names below.
The external and built-in configurations use different volume names.
Changing the Compose files alone does not move a database or profiles.
Keep the previous image, volume and encryption key for rollback.

The gateway (`miniapp-agent`) reaches the built-in worker at
`http://luxmed-watcher:8091` and `http://luxmed-watcher:8092/vnc`. For that the
watcher sets `LUXMED_BROWSER_LISTEN_HOST=0.0.0.0` inside its container; ports
8091/8092 are never published. A non-loopback listener requires a fixed
`LUXMED_WORKER_KEY` (32-byte hex, e.g. `openssl rand -hex 32`) shared by both
services; the entrypoint and Compose refuse to start without it.

Set a separate `LUXMED_INTERNAL_KEY` (32-byte hex) for gateway tickets.
Set `LUXMED_BOT_ID` for Telegram and configure the bot token on the watcher.
For web-only access, use [OIDC and a profile assignment](WEB_AUTH.md).
Each profile must appear in `LUXMED_BROWSER_ACCOUNT_IDS` or the admin fallback.
Keep secrets in the watcher's `.env`. Compose also reads shared routing values
from the shell or `--env-file`.

### External browser container

```sh
docker compose -f docker-compose.yml -f compose.miniapp.yml -f compose.browser.shared.yml up -d --build
```

Keep `compose.browser.shared.yml` last. The watcher runs the `slim` target with
`LUXMED_BROWSER_MODE=external` and talks to the `browser` service
(`tools/browser-session/Dockerfile.shared`) at `http://browser:8091`. Profiles
live in the `browser-profiles` volume, the watcher's data in `watcher-data`.

### Legacy single-account VNC browser

```sh
docker compose -f compose.browser.yml up -d --build
```

Unchanged apart from the watcher using the `slim` target in external mode. To
add the gateway, append `-f compose.miniapp.yml` and set
`LUXMED_GATEWAY_BROWSER_SHARED=0`,
`LUXMED_GATEWAY_BROWSER_API_URL=http://browser:8091` and
`LUXMED_GATEWAY_BROWSER_VIEWER_URL=http://browser:8092/vnc`.

### No browser

`LUXMED_BROWSER_MODE=off` runs only the watcher and clears
`LUXMED_BROWSER_SHARED`, `LUXMED_BROWSER_API_URL` and
`LUXMED_BROWSER_VIEWER_URL`.

## Commands

The default command is `luxmed-watcher`; arguments starting with `-` are passed
to it. Any other command runs directly without the browser, for example
`docker compose run --rm luxmed-watcher luxmed-mcp`.

## Environment

| Variable | Default | Meaning |
| --- | --- | --- |
| `LUXMED_BROWSER_MODE` | `builtin` with full + Mini App, otherwise `external` | `builtin`, `external` or `off` |
| `LUXMED_BROWSER_SHARED` | `1` with the Mini App, otherwise unset | Route accounts to the shared worker |
| `LUXMED_BROWSER_ACCOUNT_IDS` | `ADMIN_TELEGRAM_IDS` | Numeric browser profile keys served by the worker |
| `LUXMED_WORKER_KEY` | random per container (loopback only) | 32-byte hex worker bearer key; required for non-loopback listeners and the gateway |
| `LUXMED_BROWSER_LISTEN_HOST` | `127.0.0.1` (`0.0.0.0` in `compose.miniapp.yml`) | Worker listen address |
| `LUXMED_BROWSER_API_PORT` / `LUXMED_BROWSER_VIEWER_PORT` | `8091` / `8092` | Worker ports |
| `LUXMED_BROWSER_API_URL` / `LUXMED_BROWSER_VIEWER_URL` | loopback worker URLs when shared | Watcher's worker endpoints |
| `LUXMED_VIEWER_URL` | `http://localhost:18769` | Viewer origin accepted by the worker |
| `LUXMED_PROFILE_DIR` | `/app/data/browser-profiles` | Browser profiles, created with mode 700 |
| `LUXMED_BROWSER_READY_TIMEOUT` | `60` | Seconds to wait for the worker before failing |
| `LUXMED_STOP_GRACE_SECONDS` | `30` | Seconds between SIGTERM and SIGKILL for the children |
| `LUXMED_ALLOW_ROOT` | `0` | Set `1` to allow running the watcher as uid 0 |
| `HEALTH_ADDR` | `:8080` | Watcher health listener, also used by the healthcheck |
| `LUXMED_GATEWAY_BROWSER_SHARED` / `_API_URL` / `_VIEWER_URL` | `1` / `http://luxmed-watcher:8091` / `http://luxmed-watcher:8092/vnc` | Gateway worker endpoints (`compose.miniapp.yml`) |
| `LUXMED_HEALTH_PORT` | `8080` | Host port for the health endpoint (bound to 127.0.0.1) |

The worker process does not receive `TELEGRAM_BOT_TOKEN`, `APP_MASTER_KEY`,
`DATABASE_URL`, `LUXMED_INTERNAL_KEY`, `LUXMED_CONTROL_KEY`,
`LUXMED_WEB_OIDC_CLIENT_SECRET` or `LUXMED_WEB_SESSION_KEY`.

## Volumes and profile persistence

Everything persistent lives in `/app/data` (`luxmed-watcher-data` volume): the
SQLite database (unless `DATABASE_URL` is set) and the browser profiles in
`/app/data/browser-profiles`. Back up the whole volume; deleting the profiles
directory signs every account out of LuxMed. The Chromium binaries live
read-only in `/ms-playwright` inside the image and are not persisted.

## Security

- Non-root uid 10001; the entrypoint refuses uid 0 unless `LUXMED_ALLOW_ROOT=1`.
- Chromium keeps its sandbox: Compose applies `no-new-privileges`, Playwright's
  seccomp profile (`deploy/homelab/chromium-seccomp.json`), drops all
  capabilities and adds only `SYS_CHROOT`. `shm_size: 512mb` avoids renderer crashes.
- The worker listens on loopback unless the gateway needs it, and is never
  published. Only the health port is published, on `127.0.0.1`.
- Profiles are created with mode 700 under a 077 umask.

## Health and shutdown

`luxmed-healthcheck` (Docker `HEALTHCHECK` and Compose `healthcheck`) checks the
watcher's `/healthz` on the `HEALTH_ADDR` port and, in builtin mode, the
worker's `/healthz`. The gateway probe requests `/app`. It uses curl, wget or Node, whichever exists.

SIGTERM/SIGINT stop both processes; if either exits, the entrypoint stops the
other (SIGTERM, then SIGKILL after `LUXMED_STOP_GRACE_SECONDS`) and exits with
the first process's status. The worker saves open profiles within 25 seconds;
Compose's `stop_grace_period: 35s` leaves room for it.

## Switching from a pre-Core deployment

Stop the old watcher and retain its volume, encryption key and exact image for
rollback. Start v0 under a new Compose project name with an empty data volume
and, for PostgreSQL, a new empty schema. Use the same project name for subsequent
starts of v0. Ensure mounted directories are writable by UID 10001. Reconnect
accounts, recreate searches and grant any automatic booking consent again.
The startup check refuses unversioned application data. Copying an old browser
profile to an unrelated account can expose that account's session.

See the [web setup](WEB_AUTH.md) for standalone OIDC access and
[Core](CORE.md) for ownership recovery after an unexpected stop.
