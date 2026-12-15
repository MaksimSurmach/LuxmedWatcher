# Private console

Run `docker compose exec luxmed-watcher luxmed-watcher ctl --help` or use the same binary under the service account. The examples below use a shell function for brevity.

```sh
watcherctl() {
  docker compose exec -T luxmed-watcher luxmed-watcher ctl "$@"
}
watcherctl status
watcherctl web on
watcherctl login
```

The client opens a private Unix socket under the service user's cache directory and exits after one command. It does not open the database. The restricted Control API and MCP continue using their own socket and permissions. Anyone with access to the console can manage the installation and the **local owner's** data. There is no user selector. OIDC and Telegram identities require their own login and binding.

## Operator commands

- `status` shows web, mini and telegram settings. Use `GET /healthz/adapters` for current service availability.
- `web on`, `mini off` and `telegram off` change the running installation. [Configuration precedence](LOCAL_WEB.md#runtime-switches) also applies after a restart.
- `login` prints a one-time web login code. `code` and `enroll` are equivalent. Keep this output private.
- A configured primary Telegram administrator can use `/interfaces` in a private chat, then `/interfaces web on confirm` or `/interfaces mini off confirm`. The chat cannot issue a web login code or switch off its own polling.

## Local owner

Connect LUX MED in the dashboard or run `docker compose exec luxmed-watcher luxmed-watcher ctl account login` from an interactive terminal. Both prompts hide input. For automation, pipe two lines from a secret manager to `watcherctl account login`, login first, password second. Never put credentials on the command line. The password flow stores encrypted credentials. If the portal requires interactive verification use the web viewer.

```sh
watcherctl account status
watcherctl account verify
watcherctl directory cities
watcherctl directory search 1 kardiolog
watcherctl directory providers 1 2
```

Use IDs returned for your account. The example below uses illustrative IDs. Creating an active search schedules portal checks. To edit, pass a complete filter object to `watches edit ID VERSION`. Read the current ConfigVersion from `watches list` before changing a search.

```sh
watcherctl watches create <<'JSON'
{"Name":"Example","CityID":1,"ServiceID":2,"NextDays":7,"CheckIntervalSeconds":600}
JSON
watcherctl watches list
watcherctl watches show 1
watcherctl watches pause 1 1
watcherctl slots 20 0
watcherctl place 42
watcherctl bookings
watcherctl channels available
watcherctl channels connect email
watcherctl channels list
```

- [Doctor rules](PLACES.md) work in the same JSON filter. An edit of a search with doctor lists must include `DoctorRules`. Use `"DoctorRules":{}` to clear them deliberately. New and edited searches always start with automatic booking off.
- `watches check ID` refreshes results without booking a visit, even with automatic booking enabled. The normal account cooldown applies. List commands return JSON arrays, including `[]` for an empty list.
- `book SLOT_ID --confirm` submits a **real** booking. `watches autobook ID VERSION on --consent` allows future automatic bookings. Use `off` instead of `on --consent` to revoke. After a lost response check the patient portal before taking further action.
- `channels set DESTINATION_ID KIND on|off` changes one subscription. `channels disconnect DESTINATION_ID` revokes a configured destination or browser. Web Push registration requires the browser's permission dialog.
- Commands print JSON data or OK on success. A failure goes to stderr with a nonzero exit code. Re-read state on a version conflict.
