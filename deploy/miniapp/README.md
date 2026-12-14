# Telegram Mini App over HTTPS

The bot sends a Mini App button in a private chat. Watcher validates fresh
Telegram launch data and checks the user's status and assigned profile on
every request. The authenticated app exchanges a single-use launch ticket
(valid for five minutes) for a WebSocket ticket (valid for 45 seconds). Chat links contain no ticket. An idle viewer
closes after ten minutes and requires an explicit retry.
One Go container serves both the Mini App and the web dashboard. Chromium
runs only during interactive sign-in.

## Ubuntu

This example keeps the existing Traefik route over WireGuard. The public
HTTPS edge handles TLS, so the phone needs no VPN. For other environments
see [deployment](../../docs/DEPLOYMENT.md).

**Before upgrading**, [check the existing volumes and database version](../../docs/DEPLOYMENT.md#upgrading).
Run only one watcher per bot token and database. For a new installation,
start with the [Telegram settings](../../README.md#run-with-telegram) and
add these values to `.env`.

| Variable | Value |
| --- | --- |
| `LUXMED_MINIAPP_URL` | `https://luxmed.ranus.site` |
| `LUXMED_MINIAPP_BIND` | `10.250.183.2`, the home WireGuard address |
| `LUXMED_HEALTH_PORT` | `19090` to match [gateway.yaml](gateway.yaml) |
| `LUXMED_BROWSER_ACCOUNT_IDS` | Comma-separated profile keys. Defaults to `ADMIN_TELEGRAM_IDS`. Include assigned invitees. |
| `LUXMED_MINIAPP_LINK` | Optional direct link, for example `https://t.me/<bot>/app` |

`LUXMED_MINIAPP_LINK` lets a found time in a chat card open in the Mini App, while the card's Book button goes straight to the LUX MED portal. Telegram widgets can open a Mini App only through a t.me link. To get one, send `/newapp` to @BotFather, choose this bot, and set the Web App URL to `LUXMED_MINIAPP_URL` followed by `/mini`, for example `https://luxmed.ranus.site/mini`. Pick a short name such as `app`; the link is `https://t.me/<bot>/<short name>`. Without the variable, tapping a found time opens the portal and the card has no Book button.

```sh
docker compose up -d --build
```

Traefik forwards the UI and API routes to `10.250.183.2:19090`, including
WebSocket upgrades for `/vnc`. Watcher obtains the bot ID from Telegram.

For a new Telegram user, ask them to send `/id` in a private chat.
Add the assigned profile key to `LUXMED_BROWSER_ACCOUNT_IDS` alongside
existing keys and recreate the watcher. Invitations do not grant a profile.
Keep `deploy/homelab/chromium-seccomp.json` beside the Compose project.
Without `LUXMED_MINIAPP_URL` the built-in interactive viewer is unavailable.
The startup log reports how many active Telegram accounts lack profiles.

## Optional external browser backends

Only for the [external shared worker](../../docs/DEPLOYMENT.md#optional-external-browser),
set `LUXMED_WORKER_KEY` with `openssl rand -hex 32`. Remove explicit
`LUXMED_BROWSER_ROUTES` when switching to this worker.

- Set `LUXMED_BROWSER_BACKEND=chromium` for one local Chromium process. The worker downloads the pinned Playwright headless shell to its cache on first use if it is absent. Each account gets an isolated context and a private state file with cookies, local storage and IndexedDB.
- Set `LUXMED_BROWSER_BACKEND=steel` and `STEEL_BASE_URL` to the private origin of a self-hosted Steel server. The worker connects over CDP and uses the same per-account state storage. If the server returns a debugger address unreachable from the Docker network, configure `STEEL_CDP_URL` with the trusted CDP URL. Keep Steel's API and debugger on a trusted network. Self-hosted Steel serves one session at a time, so concurrent requests wait for a subsequent check. Use an instance reserved for this worker if other clients can create Steel sessions.

```sh
docker compose -f docker-compose.yml -f compose.miniapp.yml -f compose.browser.shared.yml up -d --build
```

The worker uses direct HTTP for searches, session checks and token renewal.
Its `browser-profiles` volume is separate from the watcher's `watcher-data`.

## Quick procedure selection

Open **Recommendations** from the Mini App home to see services from your Lux Med referrals, recent searches, saved searches and popular services. Choose a city to load the suggestions. **Referrals** opens the official portal's **Skierowania** section for referral-based booking.

## Legacy setup with dedicated noVNC workers

Assign one dedicated browser worker, private Docker network and profile volume to each Telegram user ID. The users share the Go service and city and procedure dictionaries, with separate search settings, slot history and LuxMed sessions. The provider evaluates appointment availability through each user's worker. Keep only administrators in `ADMIN_TELEGRAM_IDS`. An admin assigned to a browser can issue `/invite` codes. After the assignment is deployed, the invited user opens the private chat and sends `/start CODE`. A worker assignment alone does not activate an account.

To add a second user, put the following route in `.env`. Replace the example IDs with the existing owner's Telegram ID and the new user's Telegram ID. Keep the first worker named `browser` to preserve the owner's current profile. Explicit routes replace the default single-owner mapping.

```dotenv
LUXMED_BROWSER_ROUTES='{"10001":{"api":"http://browser:8091","viewer":"http://browser:8092/vnc"},"10002":{"api":"http://browser-two:8091","viewer":"http://browser-two:8092/vnc"}}'
```

Keep the original project name when applying the additional Compose file.

```sh
docker compose -p luxmed-watcher-mvp -f compose.browser.yml -f compose.miniapp.yml \
  -f compose.browser.second.yml up -d --build
```

Only the Go watcher joins both networks. The secondary worker publishes no host ports. For more users add another unique service, private network and profile volume, then add the corresponding route. Keep the service and volume unique even if both people use the same clinic. Do not route more than one user to the same worker. The Go scheduler runs up to three checks in parallel across accounts and serializes checks within an account.

## Public ingress

On `contabo-main`, check a healthy response from the live Traefik pod before applying [gateway.yaml](gateway.yaml). The manifest contains its own selectorless service and WireGuard endpoint. It uses the existing TLS configuration and leaves the other routes in place.

```sh
sudo kubectl -n traefik exec deploy/traefik -c traefik -- \
  wget -S -q -O /dev/null -T 5 http://10.250.183.2:19090/healthz
sudo kubectl apply -f deploy/miniapp/gateway.yaml
curl -fsS -o /dev/null -w '%{http_code}\n' https://luxmed.ranus.site/mini
# Expect 404 on the public host. Both health routes stay on the private network.
curl -sS -o /dev/null -w '%{http_code}\n' https://luxmed.ranus.site/healthz
```

## App and settings

Send `/start` in the private bot chat for the welcome card and its buttons, or `/app` to open the Mini App directly. The app shares the bot's searches, slot history and user preferences. Telegram clients without widget support can use the inline keyboard under the card. New searches start active. The app can edit or pause them, and notices can open the history screen. Preferences set the default city and language for the app, the bot and notifications. Polish, English, Russian, Belarusian and Ukrainian are available. The procedure catalogue keeps the original Polish names. Add display translations to `internal/procedures/names.json`; when a translation is missing, the app and bot show the Polish source. The app exchanges a Telegram launch proof for a short-lived API session. Connecting a browser also requires a fresh Telegram launch. Reopen the Mini App when it asks for a fresh launch.

Use **Settings → Sign in to LuxMed** or send `/connect` to open the server's Chromium. Opening the dashboard alone does not check or refresh the LuxMed session.

## Private API and Claude Code

Add a separate 32-byte hex `LUXMED_CONTROL_KEY` to the watcher's `.env`. Generate it with `openssl rand -hex 32` and keep that file private. By default the key is assigned to the sole Telegram admin. Set `LUXMED_CONTROL_TELEGRAM_ID` explicitly if there are multiple admins or if Claude should manage a specific invited account. The assigned user must be active and have a browser. Recreate the watcher after changing the key or assignment.

Control serves HTTP over a private Unix socket in the watcher's cache directory.
On Linux this is `$XDG_CACHE_HOME/luxmed-watcher/control.sock`, or
`~/.cache/luxmed-watcher/control.sock` when unset. Docker uses
`/tmp/luxmed/luxmed-watcher/control.sock`. Watcher and MCP must run as
the same user. The public listener has no Control routes. All requests require `Authorization: Bearer <LUXMED_CONTROL_KEY>`. The workspace excludes visits and login details. Only interactive clients can change ratings consent.

| Method and path | Operation | JSON body |
| --- | --- | --- |
| `GET /v1/workspace` | List this user's searches, preferences and interval limits | |
| `GET /v1/cities` | List cities | |
| `POST /v1/procedures` | Search a city's procedures in the user's locale | `{"CityID":1,"Query":"dermatolog","Offset":0}` |
| `POST /v1/providers` | List doctors and facilities for a procedure | `{"CityID":1,"ServiceID":2}` |
| `POST /v1/preferences` | Set locale and default city. Use city ID 0 to clear it. | `{"Locale":"pl","CityID":1}` |
| `POST /v1/searches` | Create a search or replace its filters by ID | `{"CityID":1,"ServiceID":2,"NextDays":14,"CheckMinutes":5}` |
| `POST /v1/searches/status` | Pause or resume a search by ID | `{"ID":3,"ConfigVersion":1,"Status":"paused"}` |

When saving a search, supply `NextDays` from 1 to 90 or both `DateFrom` and `DateTo` as YYYY-MM-DD. Optional filters are `DoctorID`, `FacilityIDs`, and `TimeWindows`, for example `[{"weekday":1,"from":"09:00","to":"14:00"}]`. Weekdays run from 1 (Monday) to 7 (Sunday). Use 0 for a single window that applies every day. Resend all filters when editing. Include the current `ConfigVersion` from the workspace for edits and status changes. On HTTP 412 or 428 reload the workspace. An edit preserves the active or paused status. Successful writes return HTTP 204. HTTP 409 means the owner needs to sign in to Lux Med again.

Use Claude Code over stdio. From the machine running Claude Code, set up a trusted SSH alias `luxmed-home` for the Ubuntu host, then register the MCP server from the Claude Code project directory.

```sh
claude mcp add --transport stdio luxmed-watcher -- \
  ssh -T -o BatchMode=yes luxmed-home \
  sudo -n docker exec -i luxmed-watcher-mvp-luxmed-watcher-1 luxmed-mcp
```

Replace the example container name with the running watcher's name from `docker compose ps`. Use an existing administrator SSH identity. The MCP process inherits the key inside the container. Claude Code receives only the seven configuration tools and their results. Start with `get_workspace`. The standalone `luxmed-mcp` command can also run directly alongside the core with the same key and user cache directory.

## Manual acceptance

1. From a phone on cellular data send `/connect` to the bot and open the latest **Open LuxMed** button.
2. Complete MFA on the LuxMed page in the server's Chromium. Wait for the dashboard, then press **Close** in the Mini App.
3. Confirm **Check connection** reports connected. Check that a subsequent scheduled search reaches the appointment API after the viewer has closed.
4. Check `docker compose top` after closing the viewer. In the default
   installation only the Go watcher should remain. Inspect
   `docker compose logs --since 3h luxmed-watcher` for scheduled check results.
   Keep the existing check interval. LuxMed controls when a new login is required.

## Rollback

Stop the new service before restoring the original project, matching images,
volumes, keys and proxy binding. Preserve the SQLite and Chromium volumes.
Remove the resources from `gateway.yaml` only if retiring this public route.
