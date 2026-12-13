# Web sign-in without Telegram

The dashboard and the Chrome sign-in viewer can be used from a normal browser through OpenID Connect (OIDC). Telegram Mini App access keeps working unchanged and the two can run side by side. Web sign-in is off unless `LUXMED_WEB_OIDC_ISSUER` is set.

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

## App wiring (internal/app)

```go
web, err := webauth.FromEnv(miniApp.Origin()) // nil, nil when LUXMED_WEB_OIDC_ISSUER is empty
if err != nil {
	return err
}
dashboardCfg.WebAuth = web // a typed nil *webauth.Service is treated as disabled
dashboardCfg.ResolveIdentity = identities.Resolve // func(ctx, issuer, subject string) (domain.User, error)
dashboardCfg.ProfileKey = identities.ProfileKey   // func(domain.User) int64
```

- `ResolveIdentity` must return `miniapp.ErrUnknownIdentity` (or wrap `sql.ErrNoRows`) for identities without an account (403). Other errors give 503. Inactive users get 403.
- `ProfileKey` indexes the `browsers` map, the gateway workers and `POST /ticket/{profile}` on the gateway. When nil it falls back to `user.TelegramUserID`, which keeps Telegram-only installs unchanged. It must return the same key for the Telegram and web paths of a user.
- Web sign-in needs `ResolveIdentity` as well as `WebAuth`; either alone keeps the dashboard Telegram-only.
- `SyncAppMenu` is skipped for users without a Telegram ID.
- Known limitation: `storage.SelectBrowserLogin`/`ChooseBrowserLogin` key login attempts by `TelegramUserID`. Web-only users (Telegram ID 0) would share one attempt slot, so these should be keyed by `user.ID`.
