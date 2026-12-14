# LuxMed browser sign-in

## Built-in login

The [default watcher](../../docs/DEPLOYMENT.md) starts `login.mjs` only for
an interactive sign-in. Go supplies an absolute `LUXMED_PROFILE_DIR`, one
numeric `LUXMED_PROFILE_ID` and a private Unix socket path in
`LUXMED_LOGIN_SOCKET`. The helper prints `ready`, accepts one WebSocket
upgrade at `/vnc` with the `binary` subprotocol and opens sandboxed Chromium.
Disconnecting saves the profile and closes the helper. Go uses that profile
for ordinary HTTP requests. Run `node --test login.test.mjs` after installing
dependencies to exercise this flow with a local fixture.

## Desktop experiment

This desktop helper checks access to the reservation page in a dedicated Chrome profile. Sign-in and MFA happen on the official LuxMed page. Chrome keeps the session in `~/.luxmed-watcher/chrome-profile`. The helper keeps Chrome’s normal sandbox and platform credential protection. It reports a status for the planner to consume in a future integration.

## Sign in and check the profile

Install Node.js 22 or later and Google Chrome. Open this directory on the machine that will run the browser.

```sh
npm ci
npm run --silent connect
npm run --silent check
```

The `connect` command opens Chrome for manual sign-in. If Chrome offers to remember the password, decline. It waits up to ten minutes for the portal to open the dashboard or reservation page, then checks the reservation form and closes that Chrome instance. The `check` command starts a fresh Chrome instance with the same profile and opens the reservation form once.

| JSON status | Exit code | Meaning |
| --- | --- | --- |
| `ready` | 0 | The protected reservation form opened |
| `needs_login` | 2 | LuxMed asked the user to sign in |
| `unavailable` | 3 | Chrome, the portal or the form could not be verified |

For the live experiment, record only the time and status after connecting, reopening Chrome, and leaving the profile idle. The actual LuxMed session lifetime and persistence across Chrome restarts need a confirmed positive live run.

## Integration boundary

The planner can keep a browser profile on the same trusted host that runs the browser and request ordinary read-only portal checks. A return to the login page should pause those checks and prompt the user to reconnect in that profile. Use the official page as a top-level window. The login response observed on 20 November 2026 returned `X-Frame-Options: SAMEORIGIN`.

This prototype checks readiness only. The discovery of slots and the Telegram connection flow still use the existing Go code. Run `npm test` to exercise sign-in, profile restart and session expiration against a local fixture.

## Shared worker (`shared-server.mjs`)

The shared worker serves every browser account of one watcher: the portal API on port 8091 and the screencast viewer on port 8092. Only the [optional external layout](../../docs/DEPLOYMENT.md#optional-external-browser) starts it as a separate container using `Dockerfile.shared` and `compose.browser.shared.yml`.

`worker-config.mjs` reads its settings from the environment and fails fast (exit code 78) on invalid values:

| Variable | Default | Meaning |
| --- | --- | --- |
| `LUXMED_WORKER_KEY` | required | 32-byte hex bearer key shared with the watcher |
| `LUXMED_BROWSER_LISTEN_HOST` | `0.0.0.0` | IP address both listeners bind to; a non-loopback address needs a fixed key |
| `LUXMED_BROWSER_API_PORT` | `8091` | Portal API port |
| `LUXMED_BROWSER_VIEWER_PORT` | `8092` | Screencast viewer port |
| `LUXMED_VIEWER_URL` | `http://localhost:18769` | Origin the viewer accepts WebSocket connections from |
| `LUXMED_PROFILE_DIR` | `/profiles` | Saved browser profiles (sign-in state); keep it on a private volume, mode 700 |
| `LUXMED_BROWSER_BACKEND` | `chromium` | `chromium` (bundled headless shell) or `steel` |
| `LUXMED_CHROMIUM_PATH` | Playwright's browser | Explicit Chromium executable |
| `STEEL_BASE_URL`, `STEEL_CDP_URL` | unset | Steel backend endpoints |

On SIGTERM or SIGINT the worker stops accepting requests, reports `503` on `/healthz`, waits for in-flight portal requests and saves open profiles, then exits within 25 seconds. A second signal exits immediately.

Run the tests with `npm ci && npm test` (or `node --test`).

## Single-account Docker MVP

From the repository root, prepare `.env` with the bot token, app master key and exactly one `ADMIN_TELEGRAM_IDS` value. Start both services:

```sh
docker compose -f compose.browser.yml up -d --build
```

The watcher uses SQLite in its own named volume by default. The Chrome profile lives in a separate volume inside the browser worker. Worker requests are limited to the LuxMed reservation dictionaries and appointment availability, behind the Docker network. The browser uses a non-root account with its sandbox enabled. The seccomp profile comes from [Playwright's Docker distribution](https://github.com/microsoft/playwright/blob/v1.65.1/utils/docker/seccomp_profile.json). The container adds the narrow chroot capability required for Chrome's namespace sandbox.

From the workstation that runs Telegram, forward localhost port 18769 to port 18769 on the Docker host over SSH. On that workstation send `/connect` in the owner's private bot chat and open the one-time address. In the server view, sign in to LuxMed, complete MFA and close the viewer. Use `/new` to configure a watch. When the watch runs successfully, the bot's logs include `scheduled slot search completed` with a match count.

The MVP's viewer is available only through the workstation's SSH forward. The bridge expires a launch address after five minutes and closes an interactive viewer after ten minutes. It keeps Chrome running when the viewer disconnects. LuxMed controls the lifetime of the authenticated profile and can require manual steps for particular services.

### Session evidence

The worker logs `luxmed_session_check` after each fresh portal check. A later
`ready` confirms the browser could still open the protected reservation form.
The worker does not navigate or call a refresh endpoint for telemetry.

`luxmed_session_refresh_response` records a response from the known LuxMed
token refresh path when the portal itself requests it. It records HTTP status,
whether a service worker provided the response, and the presence of
`Set-Cookie` or `Authorization-Token` headers. Compare those events with later
`ready` checks to investigate renewal. Header presence alone cannot establish
that the session was extended. The logs contain status and header presence only.
