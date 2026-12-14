# Web sign-in without Telegram

The dashboard and the Chrome sign-in viewer can be used from a normal browser through OpenID Connect (OIDC). Telegram Mini App access keeps working unchanged and the two can run side by side. Web sign-in is off unless `LUXMED_WEB_OIDC_ISSUER` is set.

## Schedule entry points

Use `/app` for the browser and `/mini` for Telegram on the same origin. Older
Telegram launches at `/app` still authenticate with signed init data. An
unverified `/mini` launch must reopen from the bot, even in a signed-in browser.
The URL never selects an account. Both clients read `POST /api/dashboard/schedule`
under the same ownership checks as the other dashboard actions. A notification
first resolves its slot through `history`. The private Control API has no schedule route.

## Flow

1. `GET /app` outside Telegram calls `POST /api/dashboard/web/session`. Without a session it shows **Sign in**, a link to `GET /api/dashboard/web/login`.
2. `web/login` stores state, nonce and a PKCE verifier in the sealed, 10-minute `__Host-luxmed_oidc` cookie and redirects to the provider (authorization code flow, `S256`).
3. `GET /api/dashboard/web/callback` checks state, exchanges the code with the verifier, verifies the ID token (signature via JWKS, `iss`, `aud`, `azp`, `exp`/`iat`/`nbf`, nonce) and sets `__Host-luxmed_web`: AES-GCM sealed `{issuer, subject, expiry}`, `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`. It answers `303 /app` with `Referrer-Policy: no-referrer`. Provider access and refresh tokens are discarded.
4. Each browser tab calls `POST /api/dashboard/web/session` once. The response includes an opaque `binding` for the current login, account and profile. Keep it in memory and supply it as `X-Watcher-Web-Session` with every subsequent cookie-authenticated dashboard request, logout and `POST /api/session`. A changed login or account mapping causes a 401. Discard the tab state and start again. A 403 bootstrap for an unmapped subject also provides a binding so the user can sign out. A binding alone cannot authenticate a request. The exact `Origin` must match `LUXMED_MINIAPP_URL`, and `Sec-Fetch-Site`, when sent, must be `same-origin`. The account comes from `ResolveIdentity(issuer, subject)`, and the browser profile from `ProfileKey(user)`.
5. Chrome sign-in and MFA: `connect` and `resume-viewer` accept the cookie instead of fresh Telegram init data. For web sessions they return `{"ticket": "<launch ticket>", "url": "/?embedded=1&lang=…"}`, and the dashboard hands the ticket to the viewer iframe in memory. The viewer calls `POST /api/session` with `{ticket}` and the cookie. The gateway asks the dashboard's `viewer-access`, which returns `{"profile": <key>}`, and checks the single-use launch ticket for that profile's worker. The 45-second viewer token travels in the WebSocket subprotocol header. The gateway checks the web login and profile again on WebSocket upgrade.
6. `POST /api/dashboard/web/logout` clears the cookie. Sessions expire after `LUXMED_WEB_SESSION_TTL` and are not renewed. Signing out clears the local cookie. It does not terminate the identity provider session. Cached signing keys expire after 24 hours. An unsuccessful refresh cannot extend that deadline.

No session, ticket or token is placed in a URL. The provider's `code` and `state` arrive in the callback query, as OIDC requires, and the callback immediately redirects to a clean URL.

The gateway forwards only `__Host-luxmed_web` and `__Host-luxmed_oidc` to the watcher and strips every other cookie.

## Configuration

Register a confidential (or public PKCE) client at the provider with redirect URI `<LUXMED_MINIAPP_URL>/api/dashboard/web/callback`.

Watcher (`luxmed-watcher`), which serves `/api/dashboard/*`:

| Variable | Required | Meaning |
| --- | --- | --- |
| `LUXMED_WEB_OIDC_ISSUER` | yes, enables web sign-in | Exact issuer URL (https) |
| `LUXMED_WEB_OIDC_CLIENT_ID` | yes | Client ID; must be in the ID token `aud` |
| `LUXMED_WEB_OIDC_CLIENT_SECRET` or `LUXMED_WEB_OIDC_CLIENT_SECRET_FILE` | for confidential clients | Client secret; omit for a public PKCE client |
| `LUXMED_WEB_OIDC_SCOPES` | no | Default `openid` |
| `LUXMED_WEB_SESSION_KEY` | yes | At least 32 random bytes, base64 or hex (`openssl rand -base64 32`). Rotating it signs everyone out |
| `LUXMED_WEB_SESSION_TTL` | no | Go duration, default `12h` |
| `WATCHER_IDENTITIES` | yes | JSON list mapping identities to accounts and browser profiles, e.g. `[{"issuer":"https://id.example","subject":"248289761001","profile":1001}]` (parsed by the app wiring) |
| `LUXMED_MINIAPP_URL` | yes | Public https origin, also used for the redirect URI |

Gateway (`miniapp-agent`):

| Variable | Meaning |
| --- | --- |
| `LUXMED_WEB_OIDC_ISSUER` | Any non-empty value enables cookie forwarding, the login/callback proxy and viewer exchange without init data. The gateway holds no OIDC secrets |
| `LUXMED_BOT_ID` | Optional when web sign-in is enabled. Without it Telegram init data is rejected |
| `LUXMED_BROWSER_SHARED=1`, `LUXMED_BROWSER_ACCOUNT_IDS` | Numeric browser profile keys, the same values `ProfileKey` returns |

## Starting the standalone dashboard

1. Set APP_MASTER_KEY and the OIDC variables above. Pick a new positive profile key, for example 1001. Set LUXMED_BROWSER_ACCOUNT_IDS to 1001 and use the same profile in WATCHER_IDENTITIES. Use the provider's exact issuer and subject. Keep TELEGRAM_BOT_TOKEN empty for web-only access.
2. Generate independent 32-byte hex keys for LUXMED_INTERNAL_KEY and LUXMED_WORKER_KEY. Configure the public HTTPS origin and reverse proxy to the gateway on 127.0.0.1 port 19090, including WebSocket upgrades. Keep the internal ticket and worker ports private.
3. Run `docker compose -f docker-compose.yml -f compose.miniapp.yml up -d --build`. Open `/app` on the public origin. Sign into Watcher first. Then connect the LuxMed account through the viewer or the password form.
4. To share an existing Telegram account, first activate that account in its private chat. Set both `telegram_id` and `profile` in the same allowlist entry to the verified numeric Telegram ID. This is an explicit operator grant. Existing subjects cannot be transferred. A matching name, email or numeric subject grants no access.
5. The optional `webhook` field holds the recipient reference for the [signed webhook](../adapters/webhook/README.md). Removing an entry and restarting denies future web requests and disables its managed webhook. Stored watches survive. Pause them separately to stop checks.

The host rechecks issuer, subject, owner and profile on every request.
Login attempts use the internal user ID across all transports. Browser-only
users never share a Telegram ID as a credential key. The server tracks active
cookie digests in memory. Logout revokes the current cookie and a restart ends
all web sessions. During a web viewer connection the gateway checks authorization
every ten seconds and closes the stream when the check fails.

## Link Telegram from the web

Use a primary web identity with an assigned browser profile. Enable the bot
with TELEGRAM_BOT_TOKEN and set LUXMED_BOT_ID on the gateway for Mini App
access. Keep the original WATCHER_IDENTITIES entry and profile unchanged.

1. In a private chat with this bot send `/id`. Enter the returned number in
   web settings. Check the number before creating a code.
2. Within five minutes send `/link CODE` to that bot from the same chat.
   The bot must be able to delete the command. Do not send the code in URLs.
   An admin, an active account or a pending account with existing data cannot
   be taken over. The secondary login grants access to the shared account.
3. Refresh the settings. Choose event types separately for each destination.
   Disabling alerts keeps the login. Unlinking permanently retires the subject,
   closes linked viewer access and revokes dependent destinations. The web
   login, searches, visits and original Chromium profile remain available.

For private Control, pair LUXMED_CONTROL_KEY with WATCHER_CONTROL_ISSUER and
WATCHER_CONTROL_SUBJECT matching a provisioned identity and routed browser.
Use LUXMED_CONTROL_TELEGRAM_ID only for the separate Telegram mode. Control
keeps its restricted search permissions in either mode.
