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
evolve while v0 stabilizes. First-party handlers also use scoped queries and
the host runner directly. They share the account coordinator, booking claims
and versioned search commands with the public Session.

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
    Senders: senders,
})
if err != nil { return err }
defer engine.Close()
// Register handlers that close over engine, then start the host's HTTP server.
// Propagate server shutdown by cancelling ctx. Run blocks until shutdown.
return engine.Run()
```

- **Identity.** `Session(ctx, issuer, subject)` resolves an active identity.
  `BeginLink` creates a five-minute proof for one exact new non-Telegram
  identity. The target adapter separately authenticates that identity before
  `ConfirmLink`. Only the primary can link and unlink. Revoked subjects stay
  reserved. Delivery addresses are independently verified and revoked.
- **Account.** Use `LoginMode`, `SignInAttempt`, `ChooseBrowser`, `ViewerTicket`
  and `VerifyLogin`. Supply trusted Workers by profile and a Viewer issuer that
  binds the ticket to the requester. Cancel the attempt context on abandonment.
  Keep both credential revisions when changing mode. `ForgetCredentials`
  removes the stored password. Web authentication and LuxMed login are separate.
- **Search.** Resolve cities, services, recent/popular procedures and providers.
  Call Cities before saving a preferred city or favorite. CreateWatch starts
  disarmed. Read Watches again after every mutation. Pass ConfigVersion to
  UpdateFilters, SetStatus and SetAutoBook. A stale write requires a fresh view.
  The dashboard returns 428 for missing versions and 412 for stale ones.
  Its short manual check reports availability. Scheduled checks handle automatic
  booking for armed searches. Control/MCP cannot arm or resume automatic booking.
- **Results.** AvailableSlots and SlotDetails return display fields. HideSlot,
  BookSlot, Bookings and SetReminders act only on the resolved owner. The database
  arbitrates concurrent claims by user and fingerprint. An uncertain confirmation
  stays blocked until reconciled with the provider.
- **Delivery.** Register a verified address through store.DestinationRegistrar.
  Map a delivery.Route to a delivery.Sender in Config. Use Destinations and
  SetSubscription for user choices. Each event captures its recipients at creation.
  Accepted stores an opaque receipt. Only ProvenUnsent allows automatic retry.
  Unknown and rejected sends require separate handling. See
  [webhook adapter](../adapters/webhook/README.md) for a signed integration.
  WhatsApp and Viber require a channel implementation or a webhook bridge.

## Implement another backend

Implement [store.EngineBackend](../watcher/store/backend.go) by composing the
smaller ports. Use the same handle for the owner and every mutation. Supply
the first-party adapter query interfaces only if serving those adapters.
Use [storetest.Run](../watcher/storetest/storetest.go) on an isolated database,
then exercise the complete host. A database must be able to enforce the same
atomic outcomes as both reference adapters.

| Tables | Invariant |
| --- | --- |
| users, user_identities, link_challenges, browser_bindings | Issuer and subject identify one owner. A profile is unique. Only proof digests persist |
| destinations, subscriptions | Verified routes and per-event revisions prevent stale reactivation |
| luxmed_accounts, luxmed_access, luxmed_reconnect and related tables | Credential revisions fence older submissions. Telegram reconnect keeps its rejection journal |
| watches, appointment_history | Configuration revision is separate from check progress. Only current available slots can be claimed |
| bookings, booking_exclusions, booking_messages | Persist the attempt before the external call. Confirmation, watch policy and due alerts change together |
| events, event_slots, deliveries, delivery_slots | Per-recipient state and composite owner keys. Mark sending before I/O, then save the outcome |
| watcher_schema, engine_owner | Fresh schema version and monotonically increasing ownership epoch |

## First start and rollback

Use an empty SQLite path or PostgreSQL schema and a fresh private browser
profile directory. Historical migrations were retired. Older databases are
rejected without erasing them. Recreate accounts and searches. To roll back,
stop the new instance first, then use the old binary with its original database,
profiles and matching key. Do not copy one version's tables over the other.

A graceful stop releases the owner. After a crash, confirm the prior process has
stopped and check for uncertain bookings. When the lease expires, use the exact
epoch in the startup error as WATCHER_RECOVER_OWNER_EPOCH for one start and
remove the setting. Recovery cannot replace a live lease or a newer epoch.
