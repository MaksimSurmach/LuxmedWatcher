# Working on Luxmed Watcher

Start with the command or event being changed. Trace its caller, ownership check,
transaction, external effect and result. Keep the Go module usable by an external
client without Telegram, a web server or a particular database driver.

## Map and dependency direction

| Path | Owns | Reason |
| --- | --- | --- |
| `cmd/`, `internal/app` | Processes, environment, keys, route registration, adapter lifetimes | Composition is the only layer that knows the deployment |
| `watcher/` | Public Engine, authenticated Session, scoped commands and safe views | A client imports one stable entry point |
| `watcher/model`, `watcher/watches`, `watcher/access` | Domain values, filter and consent policy, arbitration between overlapping sign-ins | The same rule must hold for every transport |
| `watcher/store`, `watcher/portal`, `watcher/delivery` | Storage capabilities, provider protocol, delivery queue and sender outcomes | Replacement implementations can import the contracts |
| `internal/core` | Shared commands, catalog, identity checks and display views | The host and embedded clients use one implementation |
| `watcher/ratings`, `internal/ratings`, `adapters/znanylekarz` | Public profile contract, consent and local matching, isolated HTTP client | Only a verified name slug crosses the network boundary |
| `internal/engine`, `internal/scheduler` | Owner lifetime, background work, account coordination, portal calls and booking attempts | All clients share the same concurrency limits |
| `adapters/luxmed`, `internal/luxmed`, `tools/browser-session` | Built-in HTTP client, portal quirks, worker protocol, Chromium profiles | Upstream changes stay behind the provider contract |
| `adapters/sqlite`, `adapters/postgres`, `internal/storage` | Driver entry points, shared SQL, schema, fencing, transactions | Keep SQL and dialect differences together |
| `internal/bot`, `internal/miniapp`, `internal/webauth`, `internal/viewer`, `tools/miniapp/web` | Telegram, dashboard, private Control, OIDC, views and transport state | Authenticate and translate at the edge |
| `adapters/webhook`, `internal/bot/delivery.go` | Signing, formatting and network delivery | Each route handles its own receipts and failures |
| `deploy/container`, root Dockerfile and Compose files | Health, browser packaging, mounts | Go runs as PID 1 and starts Chromium only for interactive sign-in |

Use `watcher/model` for new public values. `internal/domain` contains compatibility
aliases. Keep exported signatures usable outside this module. The first-party
adapters receive command and query interfaces. Keep concrete factories in
the composition root. The dependency graph of `watcher` must stay free of
SQL drivers, Telegram, web adapters and concrete portal clients.
Use primary and secondary identities explicitly. Revoke dependent routes in
the same transaction and scope chat receipts by recipient and message ID.

## Design rules for Go, OOP and GRASP

- **Information Expert.** Put invariants on the value or service that has the facts.
  Validate filter combinations in `watches`. Check the expected version again in
  the transaction that changes the row. A disabled button cannot enforce policy.
- **Creator and Controller.** Construct long-lived resources in the composition
  root. Let the engine coordinate a use case through injected collaborators.
  A handler verifies a caller, decodes a command and maps the result.
- **Encapsulation.** Keep state private. Prefer value objects, explicit methods
  and composition. Avoid mutable package state, inheritance simulations, generic
  base repositories and setters that bypass invariants.
- **Low coupling and high cohesion.** Declare small interfaces next to their
  consumers. Group operations that must commit together behind one method.
  Compose the groups only at the boundary that needs them.
- **Polymorphism and protected variations.** Add a route, Sender, portal Factory
  or backend implementation where behavior varies. Extend a contract only for
  an actual use case. Keep transport SDKs, SQL and environment reads out of policy.
- **Indirection.** The outbox isolates search success from channel outages.
  A new layer must own a decision, lifecycle or independently tested boundary.
- Pass context first, propagate cancellation, wrap errors with their cause,
  classify with errors.Is/As and bound external calls. Name the owner of every
  goroutine and drain it before returning ownership.

## Invariants for every change

1. Resolve verified issuer and subject on every operation. Use internal user ID
   for ownership, ProfileKey for Chromium and destination ID for delivery. Never
   join identities by matching names, email, numeric values or chat addresses.
2. Run one engine per database. Close the engine before the backend. An expired
   epoch requires explicit recovery after the previous instance has stopped.
3. New and edited searches start with automatic booking disabled. Require the
   current ConfigVersion and explicit consent. Preserve restricted Control and MCP
   permissions. Use Warsaw calendar days when applying date filters.
4. Commit a booking claim before contacting the portal. Keep network calls outside
   SQL transactions. Unknown outcomes block repeat submissions. Complete only
   the matching attempt. Never silently retry a possibly sent message.
5. Snapshot recipients with the business event. Check owner, availability,
   destination and subscription revisions again at dispatch. Preserve the
   Telegram reconnect journal when changing recovery.
6. Keep passwords, cookies, tokens, launch tickets, raw responses and patient data
   out of logs, fixtures, PRs and ordinary views. Keep the browser sandbox enabled.
   Never point a test at a user's profile, production database or real booking.

7. Keep ratings optional and display-only. Reuse the engine service for
   verified directories, consent, cache and cancellation across all adapters.
   Do not send city, procedure, patient identity or credentials to a profile
   source. Each source requires explicit consent. Preserve unrated fallbacks.

## Verification and delegation

Run focused tests first. Before handoff run the following from the module root.
Set TEST_DATABASE_URL to an isolated disposable PostgreSQL database for parity.

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -count=1 -race ./...
go build ./cmd/...
(cd tools/browser-session && npm ci --ignore-scripts && npm test)
node --test tools/miniapp/channels.test.mjs
sh deploy/container/entrypoint_test.sh
docker compose config -q
docker build -t watcher-local .
```

Use `watcher/storetest` for backend conformance. Exercise cross-user access,
duplicate clicks, stale versions, restart and cancellation. For browser changes
verify Chromium opens only on viewer upgrade, profiles stay isolated and SIGTERM
saves the open profile and stops the helper and browser.
See [Core](docs/CORE.md), [deployment](docs/DEPLOYMENT.md) and [web login](docs/WEB_AUTH.md).

For parallel work, agree on the contract and file owners first. Use separate
worktrees for separate branches. In a shared worktree stage only owned paths.
Review each other's changes, reconcile overlapping behaviors, then test the
combined head. Record exact checks and omissions. Keep production actions and
the default branch outside a development PR unless explicitly requested.
