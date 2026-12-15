# LuxmedWatcher

LuxmedWatcher checks appointment availability and coordinates bookings through the LuxMed patient portal. Use the [Go library](docs/CORE.md), [standalone web dashboard](docs/LOCAL_WEB.md), [CLI](docs/CLI.md), Telegram, or a combination. The [default deployment](docs/DEPLOYMENT.md) runs one Go watcher in one container. Telegram, [web and Mini App](docs/DEPLOYMENT.md#web-and-mini-app) share the same service. Chromium runs only during interactive sign-in. Go handles routine portal requests.

**Upgrading from pre-Core.** Watcher rejects unversioned databases. [Preserve the previous installation](docs/DEPLOYMENT.md#upgrading) and use a fresh SQLite path or PostgreSQL schema and fresh browser profiles. Keep the old volume and key for rollback.

## Start locally

Copy `.env.example` to `.env` on a fresh install and set only `APP_MASTER_KEY` to the output of `openssl rand -base64 32`. Keep the key and database volume across restarts. Then run

```sh
docker compose up -d --build
docker compose exec luxmed-watcher luxmed-watcher ctl login
```

Open [the dashboard](http://127.0.0.1:8080/app) and enter the one-time code. Connect your LUX MED account separately in Settings. SQLite, the web dashboard and local console work without a bot or external identity provider.

- [Web and runtime switches](docs/LOCAL_WEB.md) and [multi-user OIDC](docs/WEB_AUTH.md)
- [Clinic maps, one-time location and doctor filters](docs/PLACES.md)
- [Web Push, email, calendar export and chat channels](docs/NOTIFICATIONS.md)

Only a complete scheduled search may trigger automatic booking. Manual checks from any interface refresh availability without booking. For searches with automatic booking enabled, a partial response can show times while notifications wait for a complete scheduled check. If results remain partial, narrow the date range or select fewer clinics.

## Run with Telegram

1. Create a Telegram bot with BotFather and run `cp .env.example .env`.
2. Set `TELEGRAM_BOT_TOKEN` and `ADMIN_TELEGRAM_IDS` (comma-separated numeric Telegram user IDs). Use `openssl rand -base64 32` for `APP_MASTER_KEY`. Keep the same key across restarts and backups.
3. For the [Mini App](deploy/miniapp/README.md), also set `LUXMED_MINIAPP_URL` to its public HTTPS origin and forward requests to the watcher.
4. Run `docker compose up --build -d`. The Compose volume keeps the SQLite database across container rebuilds.

To run the bot without Docker, install Go 1.26.11 or newer and load the env file into your shell.
For the built-in sign-in viewer, also [install the browser dependencies](docs/DEPLOYMENT.md#running-from-source).

```sh
set -a
. ./.env
set +a
go run ./cmd/luxmed-watcher
```

Use one running watcher per database and Telegram token. The readiness probe is `GET /healthz` at `HEALTH_ADDR` (default `127.0.0.1:8080` from source, `:8080` inside Docker). It checks the database connection.

### PostgreSQL

Set `DATABASE_URL` to a PostgreSQL URL to select PostgreSQL. If the URL is empty, `DATABASE_PATH` selects the SQLite file. Use an existing database with a dedicated role that can create and update tables in its schema. For a remote database, use TLS with server verification, for example `sslmode=verify-full`. The app initializes an empty schema and checks the version on subsequent starts.

Selecting another database starts from the data already in that database. Keep the SQLite volume if it contains accounts or watches you want to retain. Back up the database and keep `APP_MASTER_KEY` separately.

Set `RECONNECT_JOURNAL_DIR` to an application-owned, writable directory on a persistent volume. It preserves known unsent outcomes across a restart. The app first uses `<DATABASE_PATH>.reconnect` by default. If that path is unavailable with PostgreSQL, it uses a database-specific directory under `$XDG_STATE_HOME/luxmed-watcher` or `~/.local/state/luxmed-watcher`. In containers, mount a persistent volume at the configured directory to preserve it across replacement.

PostgreSQL can still start if both default paths are unavailable, or with `RECONNECT_JOURNAL_DIR=-` to disable the local journal. The process holds known unsent outcomes in memory when both stores are unavailable. If it crashes before recording an outcome durably, an outstanding send claim stays paused after restart because Telegram may already have accepted it.

After four confirmed Telegram 403 responses, delivery retries at most weekly while LUX MED sign-in is still required. A Telegram unblock update can bring that retry forward. The persisted retry also works when the unblock update expires or is missed.

## Telegram workflow

- Open the bot in a private chat and use `/start`. Admins can issue a limited-use invite with `/invite [max_uses]`.
- Use `/connect` or the account section of the Mini App to choose a sign-in method. Chrome handles interactive sign-in and verification. With **Save login and password**, the watcher verifies the credentials, encrypts both fields for this user with `APP_MASTER_KEY`, and signs in directly for background checks. Switching back to Chrome deletes the saved credentials and keeps existing watches. If LUX MED requires interactive verification, use Chrome.
  The Mini App sends credentials over HTTPS. In installations without a Mini App, the bot takes credentials in a private Telegram chat and requests deletion of each message. Telegram receives these messages before the watcher encrypts the credentials. Keep the master key separate from database backups. Switching modes removes the active database record. Existing backups follow their retention schedule.
- After connecting, use `/new` to choose a city, service, doctor or clinic filters and a check interval.
- Use `/watches` to review, change, pause or manually check a watch. `/history` opens appointment history. `/logout_luxmed` removes the saved credentials and pauses active watches.
- Tap **Book** on a found time in Telegram or the Mini App. A confirmed visit gets a separate card with a reminder switch. If LUX MED requires a questionnaire, referral or payment, complete the visit in the patient portal.
- Save a search first, then confirm **Auto-booking** for that version. Editing the filters revokes prior consent. The first matching visit that LUX MED confirms stops that search and enables reminders 24 hours and 2 hours before the visit. Reminder times that have already passed are skipped.

The default minimum between checks of the same connected account is two minutes. `DATA_RETENTION_DAYS` defaults to 180 for appointment and notification history. Set it to 0 to disable cleanup.

### Optional doctor ratings

In the web dashboard, Mini App settings or `/settings`, enable **Doctor ratings** and select **ZnanyLekarz**. Ratings are off by default. A match adds a score out of five, review count and profile link to selected doctors and available times, including notifications for searches with any doctor. Ratings have no effect on booking or slot order.

The watcher requests a public profile by a name-based URL. It never sends account data, city, procedure or appointment details to ZnanyLekarz. It requires a matching full name, city and specialty, even for an exact doctor selection. Services without a recognized specialty are skipped without a profile request. Different LUX MED IDs observed for the same full name in one city suppress the rating. This collision check lives in memory for seven days after the last observation or until restart. A name and city cannot uniquely identify every doctor. Profiles with alternate URLs, missing details or a different primary city may be skipped. The integration depends on public JSON-LD markup and can stop matching if the site changes.

SQLite and PostgreSQL share the same cache design. Each source and profile slug has one row across users. A rating expires after seven days, a missing or unrated profile after 24 hours, and a temporary error after 15 minutes. HTTP 403 or 429 pauses the source for one hour in the running process. Concurrent lookups share one request, with at most two new requests per second. A page or notification waits up to two seconds in total. Notifications skip enrichment unless there is time for a full two-second lookup plus ten seconds each for the Telegram widget and text fallback. Cold lookups recheck consent before waiting for a request slot. Turning off either switch cancels outstanding requests for that user. It cannot retract data already sent. The /watches list only reads cached ratings, with a 200 ms budget for the list. Slower lookups can populate the cache for the next view.

Embedded clients can [enable the same ratings service](docs/CORE.md#doctor-ratings) for slot views, doctor selection and notification previews.

Run `TEST_ZNANYLEKARZ=1 go test -count=1 -v ./internal/ratings -run TestPublicProfiles` to check two public examples. Normal tests use local responses.

## Architecture and verification

One Go engine coordinates requests and background checks across clients. Storage, portal and delivery use independent contracts. [Signed webhooks](adapters/webhook/README.md) can forward notices to an external integration. The [core guide](docs/CORE.md) covers the API, schema, driver conformance tests and crash recovery.

```sh
go test -race ./...
go vet ./...
```

Set `TEST_DATABASE_URL` to run storage integration tests against PostgreSQL. Tests create and remove isolated schemas and require a role with `CREATE SCHEMA` permission. The Telegram and LuxMed tests use synthetic data and local HTTP fixtures. [LuxMed API notes](docs/LUXMED_API_NOTES.md)
