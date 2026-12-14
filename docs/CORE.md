# Watcher Core

## Operating model

One Go module, one engine per database, many clients. The default executable
assembles a shared host in `internal/app`. The library opens the same engine for
a custom host. Adding a second executable to a running database is unsupported.
Remote clients talk to the existing host through an authenticated adapter.

```text
Telegram  ─┐
Web / Mini App ─┬─ verified caller ── watch service ─┐
Control / MCP ─┘       limited commands              │
custom Go adapter ── watcher.Session ────────────────┤
                                                    ▼
    provider ◄── account coordinator ◄── engine / scheduler
       │                                       │
       └── HTTP or Chromium             store transactions
                                               │
                                 events → deliveries → senders
```

The stable editing units are use cases and ports. The Go package names can
evolve while v0 stabilizes. The public façade delegates to `internal/core`. First-party
handlers use the same commands and scoped query ports. The host injects the
account coordinator once. Telegram polling and sending have separate lifetimes.
`GET /healthz` checks the database and `GET /healthz/adapters` reports the
individual adapter states without exposing identities or error details.

## Embed the library

The host provisions identities from a trusted source. It must authenticate
every incoming request before calling Session. Never forward a user-supplied
owner ID. [TestIndependentClient](../watcher/watcher_test.go) is an executable
example with a fake provider. [TestLinkedClientUsesOneProfile](../watcher/browser_test.go)
covers linking, ticket issuance and revocation.

```go
db, err := sqlite.Open(ctx, path) // or postgres.Open(ctx, dsn)
if err != nil { return err }
defer db.Close()
engine, err := watcher.Open(ctx, db, watcher.Config{
    MasterKey: key, MinimumInterval: 2*time.Minute,
    NotificationCooldown: 6*time.Hour, HistoryRetention: 180*24*time.Hour,
    Factory: luxmed.New, // github.com/maksimsurmach/luxmed-watcher/adapters/luxmed
    Senders: senders,
})
if err != nil { return err }
defer engine.Close()
// Register handlers that close over engine, then start the host's HTTP server.
// Propagate server shutdown by cancelling ctx. Run blocks until shutdown.
return engine.Run()
```

- **Identity.** `Session(ctx, issuer, subject)` resolves an active identity.
  `BeginLink` creates a five-minute proof for one exact secondary
  identity. The target adapter separately authenticates that identity before
  `ConfirmLink`. Only the primary can link and unlink. Revoked subjects stay
  reserved. An active admin can call `CreateInvite`. For an authenticated
  pending user, call `Engine.RedeemInvite` before opening a Session.
  See [Telegram pairing](WEB_AUTH.md#link-telegram-from-the-web).
- **Account.** Use `LoginMode`, `SignInAttempt`, `ChooseBrowser`, `ViewerTicket`
  and `VerifyLogin`. Supply `Config.Workers` as a map from profile keys to
  `portal.Browser` (for example `luxmed.SharedBrowser`) and a Viewer issuer that
  binds the ticket to the requester. Cancel the attempt context on abandonment.
  Keep both credential revisions when changing mode. `ForgetCredentials`
  removes the stored password. `Disconnect` also pauses searches. `CancelLogin`
  cancels a pending credential attempt. A profile on another account does
  not disable password sign-in. Web and LuxMed sign-in are separate.
- **Search.** Resolve cities, services and providers. Use `SearchProcedures`,
  `ProcedurePicks` and optional `Referrals` for the picker.
  Call Cities before saving a preferred city or favorite. CreateWatch starts
  disarmed. Read Watches again after every mutation. Pass ConfigVersion to
  UpdateFilters, SetStatus and SetAutoBook. A stale write requires a fresh view.
  Use `errors.Is` with `watches.ErrRateLimited`, `watches.ErrInactive` and
  `portal.ErrNoAccount` to distinguish failed checks.
  The dashboard returns 428 for missing versions and 412 for stale ones.
  All manual checks report availability only, regardless of timeout. Only a
  complete scheduled check can book automatically. For an armed search, the
  manual result goes directly to the caller. The timestamp and error stay with
  the last scheduled attempt, except when sign-in recovery is required. Account
  cooldowns still apply. Control/MCP cannot arm or resume automatic booking. Clients accepting partial input must call
  `watches.CheckEdit` before replacing filters to guard against missing doctor lists.
- **Results.** `ListSlots` takes a Warsaw date and a stable cursor. `ForDelivery`
  scopes it to one original notification event. Set `SlotQuery.SkipRatings` for
  address-only views. The same visibility rule excludes booked slots and
  pending or uncertain bookings across clients. `AvailableSlots` and
  `SlotDetails` return display fields. HideSlot,
  BookSlot, Bookings and SetReminders act only on the resolved owner. The database
  arbitrates concurrent claims by user and fingerprint. An uncertain confirmation
  stays blocked until reconciled with the provider.
- **Delivery.** Register a verified address through store.DestinationRegistrar.
  Matching channel and address inherit the login's revocation. For a dependent
  address with a different name use `RegisterLinkedDestination` with its exact
  issuer and subject. Unlink invalidates pending deliveries in the transaction.
  A send that has already started cannot be recalled.
  Map a delivery.Route to a delivery.Sender in Config. Use Destinations and
  SetSubscription for user choices. Each event captures its recipients at creation.
  Accepted stores an opaque receipt. Only ProvenUnsent allows automatic retry.
  Unknown and rejected sends require separate handling. See
  [webhook adapter](../adapters/webhook/README.md) for a signed integration.
  WhatsApp and Viber require a channel implementation or a webhook bridge.

## Doctor ratings

The bundled host registers the [ZnanyLekarz adapter](../adapters/znanylekarz/client.go).
A custom host can set `watcher.Config.ZnanyLekarz` to `&znanylekarz.Client{}`
or leave it nil to disable profile access. Both reference backends implement
[ratings.Cache](../watcher/ratings/ratings.go). A custom backend needs that
port only when the host supplies a provider.

- **Consent.** Let the user opt in. `Session.UpdateRatings` patches only the
  switches supplied in `model.RatingChanges`. It uses `store.RatingPreferences`.
  `Session.Preferences` saves those changes together with locale and city.
  A successful opt-out through either method or a linked client cancels
  outstanding lookups for the owner. Requests already sent cannot be recalled.
- **Doctor picker.** Load `Cities`, `SearchProcedures` and `Providers`, then
  call `Session.DoctorRating(ctx, cityID, serviceID, doctorID)`. The engine
  retains up to eight verified directories per owner for one hour.
  The client cannot supply a profile URL or a doctor's name for lookup.
- **Display.** `Slot.Rating` is optional in `ListSlots`, `AvailableSlots`,
  `SlotDetails` and `ForDelivery`. A match provides a score, review count,
  source and link. `CachedWatchRatings` returns the locally known ratings
  for exact-doctor watches keyed by watch ID. Never filter, sort or book
  based on ratings. Missing results leave the slot usable.
- **Delivery.** A sender can implement `delivery.RatingPreview` and return
  its visible slot count. The engine enriches a display copy for that route.
  Telegram applies the same preview policy after checking the private chat.
  The existing signed webhook stays unchanged.
- **Privacy.** Only a name-based slug goes to the HTTP adapter. The engine
  compares city, specialty and name locally and suppresses known namesakes.
  The profile cache and request limiter are shared by views and channels.
  [Public client tests](../watcher/ratings_test.go) exercise these boundaries.

## Implement another backend

Implement [store.EngineBackend](../watcher/store/backend.go) by composing the
smaller ports. Use the same handle for the owner and every mutation. Supply
the first-party adapter query interfaces only if serving those adapters.
Use [storetest.Run](../watcher/storetest/storetest.go) with a
`storetest.Fixture` on an isolated database. Provide two active users, a
verified route for the first, two handles on the same database, and a
credential rotation function. Supply the timestamp hook for SQLite.
Run with `TEST_DATABASE_URL` set to a disposable database for PostgreSQL,
then exercise the complete host. A database must be able to enforce the same
atomic outcomes as both reference adapters.

| Tables | Invariant |
| --- | --- |
| users, user_identities, link_challenges, browser_bindings | Issuer and subject identify one owner. A profile is unique. Only proof digests persist |
| doctor_profiles | Cache public data by source and slug with an expiry. Consent lives on users |
| destinations, subscriptions | Verified routes and per-event revisions prevent stale reactivation |
| luxmed_accounts, luxmed_access, luxmed_reconnect and related tables | Credential revisions fence older submissions. Telegram reconnect keeps its rejection journal |
| watches, appointment_history | Configuration revision is separate from check progress. Only current available slots can be claimed |
| bookings, booking_exclusions, booking_messages | Persist the attempt before the external call. Confirmation, watch policy and due alerts change together |
| events, event_slots, deliveries, delivery_slots | Per-recipient state and composite owner keys. Mark sending before I/O, then save the outcome |
| watcher_schema, engine_owner | Fresh schema version and monotonically increasing ownership epoch |

## First start and rollback

Schema v3 scopes Telegram receipts to their original recipient. Use an empty SQLite path or PostgreSQL schema and a fresh private browser
profile directory. Historical migrations were retired. Older databases are
rejected without erasing them. Recreate accounts and searches. To roll back,
stop the new instance first, then use the old binary with its original database,
profiles and matching key. Do not copy one version's tables over the other.

A graceful stop releases the owner. After a crash, confirm the prior process has
stopped and check for uncertain bookings. When the lease expires, use the exact
epoch in the startup error as WATCHER_RECOVER_OWNER_EPOCH for one start and
remove the setting. Recovery cannot replace a live lease or a newer epoch.
