# Advanced Mini App deployment

Start with the [self-hosting guide](../../docs/SELF_HOSTING.md) for the shared Chromium setup. The gateway serves the Mini App and proxies interactive browser sign-in. Telegram launch data selects the authorized account. Keep the worker and ticket API on the private Compose network.

## Reverse proxy

Send your HTTPS hostname and WebSocket upgrades to the Mini App gateway on port 19090. If the reverse proxy is on another host, set `LUXMED_MINIAPP_BIND` to an address on a private network the proxy can reach. Verify `/healthz` through the proxy, then open `/app` from your private bot chat.

For a Kubernetes reverse proxy reaching a separate Docker host, see the [example ingress](gateway.example.yaml). Replace the placeholder backend address, host, namespace, ingress class and TLS secret before using it.

## Additional accounts and browser backends

In shared mode, add each Telegram user ID to `LUXMED_BROWSER_ACCOUNT_IDS`. Keep at least one administrator in that list. An admin issues an invite with `/invite`, and the invited user sends `/start CODE` in the private bot chat. The worker keeps separate session state for each assigned account in the `browser-profiles` volume. A user assignment and an invite are both needed.

The default backend is Chromium. On first interactive sign-in, the worker downloads the pinned Playwright headless Chromium if it is missing from the persistent browser cache. Allow outbound access to the Playwright download service for that first use. Set `LUXMED_BROWSER_BACKEND=steel` and `STEEL_BASE_URL` for a self-hosted Steel server on a private network. If its advertised debugger address is unreachable from Docker, set `STEEL_CDP_URL`. Keep the Steel API and debugger private. The shared worker uses direct HTTP for background checks and opens a browser for interactive sign-in.

For a dedicated Chromium worker, use `compose.browser.yml` in place of `compose.browser.shared.yml`. The single-worker default maps one Telegram administrator to that browser. For a second worker, assign one private worker per user in `LUXMED_BROWSER_ROUTES` and also load `compose.browser.second.yml`. Use a separate profile volume per worker and keep the workers on private networks. Generate `LUXMED_INTERNAL_KEY` with `openssl rand -hex 32` for explicit routes.

```dotenv
LUXMED_BROWSER_ROUTES='{"10001":{"api":"http://browser:8091","viewer":"http://browser:8092/vnc"},"10002":{"api":"http://browser-two:8091","viewer":"http://browser-two:8092/vnc"}}'
```

Switching between shared and dedicated mode uses different browser profile volumes. Keep both if you plan to switch back and sign in again for a new profile.

## Private control API

Set a separate `LUXMED_CONTROL_KEY` from `openssl rand -hex 32`. The default owner is the sole Telegram admin. Set `LUXMED_CONTROL_TELEGRAM_ID` explicitly for multiple admins or to target an invited user. This owner must be active and have an assigned browser. Recreate the watcher after changing either setting.

The HTTP listener binds to `127.0.0.1:8094` inside the watcher container. The public Mini App host does not route to it. All requests require `Authorization: Bearer <LUXMED_CONTROL_KEY>`.

| Method and path | Operation | JSON body |
| --- | --- | --- |
| `GET /v1/workspace` | List this user's searches, preferences and interval limits | |
| `GET /v1/cities` | List cities | |
| `POST /v1/procedures` | Search a city's procedures in the user's locale | `{"CityID":1,"Query":"dermatolog","Offset":0}` |
| `POST /v1/providers` | List doctors and facilities for a procedure | `{"CityID":1,"ServiceID":2}` |
| `POST /v1/preferences` | Set locale and default city. Use city ID 0 to clear it. | `{"Locale":"pl","CityID":1}` |
| `POST /v1/searches` | Create a search or replace its filters by ID | `{"CityID":1,"ServiceID":2,"NextDays":14,"CheckMinutes":5}` |
| `POST /v1/searches/status` | Pause or resume a search by ID | `{"ID":3,"Status":"paused"}` |

When saving a search, supply `NextDays` from 1 to 90 or both `DateFrom` and `DateTo` as YYYY-MM-DD. Optional filters are `DoctorID`, `FacilityIDs`, and `TimeWindows`, for example `[{"weekday":1,"from":"09:00","to":"14:00"}]`. Weekdays run from 1 (Monday) to 7 (Sunday). Use 0 for a single window that applies every day. Resend all filters when editing. An edit preserves the active or paused status. Successful writes return HTTP 204. HTTP 409 means the owner needs to sign in to Lux Med again.

The bundled `luxmed-mcp` binary exposes these configuration operations over stdio. Run it next to the watcher, where it can read the key from its environment and reach the loopback listener. For Compose, run the following from the installation directory. The MCP client must forward stdin and stdout without allocating a terminal.

```sh
docker compose -f compose.browser.shared.yml -f compose.miniapp.yml \
  exec -T luxmed-watcher luxmed-mcp
```

Start with `get_workspace` to read the current search IDs and filters.
