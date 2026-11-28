# Self-hosting LuxmedWatcher

The full installation runs three Compose services on one host. The Go watcher handles Telegram, scheduling and storage. The Mini App gateway serves the UI and proxies browser sign-in. The browser worker keeps each assigned account's session separate. SQLite is the default database.

## 1. Configure the installation

Use Docker Engine with Docker Compose and a hostname with a trusted HTTPS certificate. Create a bot with [@BotFather](https://t.me/BotFather). Get the numeric Telegram user ID of the account that will administer the bot. If you do not know it, send your new bot a message and inspect its [`getUpdates`](https://core.telegram.org/bots/api#getupdates) response for `message.from.id` before starting the watcher. Keep the response and the bot token private.

From the repository root, copy [the sample environment](../.env.example) to `.env`, set its permissions to `600`, and fill in these settings.

| Setting | Value |
| --- | --- |
| `TELEGRAM_BOT_TOKEN` | Token from BotFather |
| `ADMIN_TELEGRAM_IDS` | Your numeric Telegram user ID. Start with one admin. |
| `APP_MASTER_KEY` | Output of `openssl rand -base64 32`. Keep this key across restarts and backups. |
| `LUXMED_MINIAPP_URL` | Your HTTPS origin, for example `https://watcher.example.com`. Leave off `/app`. |
| `LUXMED_BOT_ID` | Digits before the colon in `TELEGRAM_BOT_TOKEN` |
| `LUXMED_INTERNAL_KEY` | Output of `openssl rand -hex 32` |
| `LUXMED_WORKER_KEY` | Output of a separate `openssl rand -hex 32` command |

Configure your HTTPS reverse proxy to forward requests to `http://127.0.0.1:19090` on the Docker host and pass WebSocket upgrades through the same origin. Compose binds that port to loopback by default. If the proxy runs elsewhere, bind the gateway to a private interface reachable by the proxy. Keep the watcher and the browser worker on the Compose network.

For Caddy installed on the Docker host, replace the example hostname with yours.

```caddyfile
watcher.example.com {
    reverse_proxy 127.0.0.1:19090
}
```

[Caddy reverse proxy documentation](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)

For direct links from chat cards to a slot, register a named Mini App in BotFather using `/newapp`. Give it the URL `https://watcher.example.com/app` with your hostname and set `LUXMED_MINIAPP_LINK` to the resulting `https://t.me/<bot_username>/<app_name>` URL. The private-chat `/app` command also works with the direct link left empty. [Telegram Mini Apps](https://core.telegram.org/bots/webapps)

## 2. Start the services

```sh
docker compose -f compose.browser.shared.yml -f compose.miniapp.yml up -d --build
docker compose -f compose.browser.shared.yml -f compose.miniapp.yml ps
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:19090/healthz
```

The gateway health response is `204`. Check the same path through your HTTPS proxy, then check that `/app` loads. The watcher's own health endpoint checks its database and is available inside the Compose network.

Open your bot in a private Telegram chat and send `/start`, then `/app`. In **Settings**, connect LUX MED in Chrome and complete any MFA on the portal. Close the viewer when you reach the portal home screen. Create a search with **New search** in the app or `/new` in the chat. Check the search status after its next run. [Bot commands and booking states](TELEGRAM_UX.md)

## Bot-only setup

For a chat-only installation, fill in `TELEGRAM_BOT_TOKEN`, `ADMIN_TELEGRAM_IDS` and `APP_MASTER_KEY` and run `docker compose up -d --build`. Check `http://127.0.0.1:8080/healthz`. This Compose file publishes port 8080 on the Docker host. Restrict access to that port on your host if it is reachable from an untrusted network. This mode uses the bot's saved-login flow and skips browser sign-in and the Mini App. The private Telegram chat receives the login and password messages before the watcher encrypts their contents and requests message deletion. Use the full setup with Chrome if you want to enter credentials directly in the patient portal.

When switching to bot-only mode, clear `LUXMED_MINIAPP_URL`, `LUXMED_MINIAPP_LINK` and any `LUXMED_CONTROL_KEY` from the environment. See the volume guidance below before starting.

## Storage and upgrades

- Keep the database, `APP_MASTER_KEY` and browser profile volume across upgrades. Treat profiles like credentials because they contain authenticated session data. Back up the database and store the key separately.
- The bot-only Compose file uses the `luxmed-watcher-data` volume. The browser Compose files use `watcher-data`. When switching modes on SQLite, stop the old watcher and restore a consistent backup into the new volume with the same `APP_MASTER_KEY` before starting. Keep the old volume until you have verified the restored searches.
- Set `DATABASE_URL` to use PostgreSQL. The configured role needs to create and update tables in its schema. Use a verified TLS connection for a remote database. The watcher applies schema updates on startup. Changing the database URL does not transfer data from SQLite.
- `RECONNECT_JOURNAL_DIR` can point to a writable persistent directory for delivery recovery. By default the app uses a directory beside the SQLite path, with a local state directory fallback for PostgreSQL. With PostgreSQL, set `-` to disable the local journal.
- Use one watcher per bot token and database. To upgrade, back up your data and rerun the same Compose command with `--build`. Keep the Compose project name and its volumes.
- Default checks are ten minutes apart with a two-minute minimum per account. `DATA_RETENTION_DAYS` defaults to 180 for appointment and notification history. Read the [environment example](../.env.example) for other settings.

See [advanced deployment](../deploy/miniapp/README.md) for additional accounts, other browser backends and the private control API.
