# Local web and interface controls

The standard image runs one Watcher process. Its local web dashboard, Mini App and API share port 8080. The CLI is a short-lived client of the running process. It never opens a second engine or database.

## First sign-in

1. Set `APP_MASTER_KEY` in the operator's private environment. Use 32 random bytes encoded in Base64, generated once with `openssl rand -base64 32`. Alternatively, mount a file readable only by the service account and set `APP_MASTER_KEY_FILE` to its path inside the container. Set exactly one source. Back up the key separately from the data volume. Keep the same key on restart.
2. Run `docker compose up -d --build` and open [the local dashboard](http://127.0.0.1:8080/app). Use the exact host and port. The default origin uses 127.0.0.1.
3. Run `docker compose exec luxmed-watcher luxmed-watcher ctl code`. Paste the value of the `code` field into the sign-in form. The newest code works once for ten minutes. Do not send it over chat.
4. Connect LUX MED in Settings. Interactive login launches the bundled Chromium on demand. With `LUXMED_BROWSER_MODE=off`, use the password form. Watcher sign-in and the patient portal login are separate.

The local web session lasts up to 12 hours. Sign out to end the current session. Disabling the web interface or restarting Watcher invalidates every active local session and unused login code. For another session repeat step 3. The local web and personal CLI commands share one dedicated owner (`watcher:local`, subject `owner`). Profile 9007199254740991 is reserved. Other accounts require separate verified bindings. Never assign this identity in `WATCHER_IDENTITIES`.

## Runtime switches

```sh
docker compose exec luxmed-watcher luxmed-watcher ctl status
docker compose exec luxmed-watcher luxmed-watcher ctl web off
docker compose exec luxmed-watcher luxmed-watcher ctl web on
docker compose exec luxmed-watcher luxmed-watcher ctl mini off
docker compose exec luxmed-watcher luxmed-watcher ctl telegram on
```

| Variable | CLI name | Requirements |
| --- | --- | --- |
| `WATCHER_WEB` | `web` | Built-in local sign-in or [OIDC](WEB_AUTH.md) |
| `WATCHER_MINIAPP` | `mini` | Telegram bot token, public HTTPS `LUXMED_MINIAPP_URL` and an authorized user |
| `WATCHER_TELEGRAM` | `telegram` | Telegram bot token for bot polling |

Each mode accepts `on` (default when configured), `off` (initially stopped), or `disabled` (deployment lock). An explicit operator choice overrides the initial mode on restart, even if the command matched the original default. The deployment lock always wins. Missing prerequisites produce `unavailable`. Changes to secrets, public address or deployment locks need a restart. The local socket remains available when the HTTP dashboards are off. Keep the service user's private directory inaccessible to other users.

The default Compose binding is loopback. For a different origin set `WATCHER_WEB_ORIGIN` to the exact URL without a path. Cleartext HTTP is accepted only for loopback. Remote use requires HTTPS at the reverse proxy and WebSocket forwarding for `/vnc`. Preserve the original Host and Origin headers. A configured `LUXMED_MINIAPP_URL` becomes the shared public origin while the Mini App is configured for use. With `WATCHER_MINIAPP=disabled` set `WATCHER_WEB_ORIGIN` explicitly for remote web access. Deployment locks ignore configuration specific to the disabled interface. With both interfaces configured, the origins must match. Prefer OIDC for public multi-user installations. Configuring OIDC replaces the local code form. Legacy external browser routes require OIDC for web sign-in.
