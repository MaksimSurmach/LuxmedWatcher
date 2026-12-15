package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func outboxFixture(t *testing.T, ctx context.Context, db *DB, auto bool) (model.User, model.Watch, SearchHistoryUpdate) {
	t.Helper()
	user, watch, update := newOutboxSearch(t, ctx, db, auto)
	if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
		t.Fatal(err)
	}
	return user, watch, update
}

func newOutboxSearch(t *testing.T, ctx context.Context, db *DB, auto bool) (model.User, model.Watch, SearchHistoryUpdate) {
	t.Helper()
	user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 42, TelegramChatID: 42, Status: model.UserStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.sql.ExecContext(ctx, "INSERT INTO destinations(user_id,channel,instance,address,verified_at) VALUES($1,'other','default','private',$2)", user.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, AutoBook: auto})
	if err != nil {
		t.Fatal(err)
	}
	watch, err := db.Watch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	update := SearchHistoryUpdate{Enqueue: true, WatchID: id, ConfigVersion: watch.ConfigVersion, StartedAt: now, Complete: true, RenotifyAt: now.Add(-time.Hour),
		Appointments: []model.Appointment{{Fingerprint: "fixture", DateTime: now.Add(30 * time.Hour), RawPayload: "secret"}}}
	return user, watch, update
}

func nextDelivery(t *testing.T, ctx context.Context, db *DB, channel string, now time.Time, want bool) delivery.Claim {
	t.Helper()
	c, ok, err := db.ClaimDelivery(ctx, delivery.Route{Channel: channel, Instance: "default"}, now)
	if err != nil || ok != want {
		t.Fatalf("claim %s ok=%v want=%v err=%v", channel, ok, want, err)
	}
	return c
}

func TestOutboxIndependentDestinationsAndReceipt(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, w, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
			t.Fatal(err)
		}
		_, err := db.sql.ExecContext(ctx, "INSERT INTO destinations(user_id,channel,instance,address,verified_at) VALUES($1,'late','default','private',$2)", user.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "late", now, false)
		tg := nextDelivery(t, ctx, db, "telegram", now, true)
		other := nextDelivery(t, ctx, db, "other", now, true)
		if tg.EventID != other.EventID || tg.DestinationID == other.DestinationID {
			t.Fatal("missing fanout")
		}
		for _, c := range []delivery.Claim{tg, other} {
			to, msg, send, err := db.BeginDelivery(ctx, c, now)
			if err != nil || !send || to.UserID != user.ID || len(msg.Slots) != 1 || msg.Slots[0].RawPayload != "" || msg.Watch.ID != w.ID {
				t.Fatalf("wrong content send=%v err=%v", send, err)
			}
		}
		if err := db.FinishDelivery(ctx, tg, delivery.Result{Outcome: delivery.Accepted, Receipt: "99"}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishDelivery(ctx, other, delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: 2 * time.Minute}, now); err != nil {
			t.Fatal(err)
		}
		list, err := db.AvailableNotificationOptions(ctx, user, w.ID, 99, now, 5, NotificationOptionsCursor{})
		if err != nil || len(list) != 1 {
			t.Fatalf("lost keyboard mapping: %d %v", len(list), err)
		}
		nextDelivery(t, ctx, db, "other", now.Add(time.Minute), false)
		nextDelivery(t, ctx, db, "telegram", now.Add(time.Hour), false)
		nextDelivery(t, ctx, db, "other", now.Add(2*time.Minute), true)
	})
}

func TestOutboxClaimExpiryAndUnknown(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		_, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		type outcome struct {
			c   delivery.Claim
			ok  bool
			err error
		}
		results := make(chan outcome, 2)
		for range 2 {
			go func() {
				c, ok, err := db.ClaimDelivery(ctx, delivery.Route{Channel: "telegram", Instance: "default"}, now)
				results <- outcome{c, ok, err}
			}()
		}
		a, b := <-results, <-results
		if a.err != nil || b.err != nil || a.ok == b.ok {
			t.Fatalf("concurrent claims: %+v %+v", a, b)
		}
		if !a.ok {
			a = b
		}
		later := now.Add(2 * time.Minute)
		replacement := nextDelivery(t, ctx, db, "telegram", later, true)
		if _, _, ok, err := db.BeginDelivery(ctx, a.c, later); ok || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("old token: %v %v", ok, err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, replacement, later); !ok || err != nil {
			t.Fatalf("leased: %v %v", ok, err)
		}
		if err := db.PurgeOutbox(ctx, later.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "telegram", later.Add(time.Hour), false)
		c := nextDelivery(t, ctx, db, "other", later, true)
		if _, err := db.sql.ExecContext(ctx, "UPDATE destinations SET revision=revision+1 WHERE id=$1", c.DestinationID); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, c, later); ok || err != nil {
			t.Fatalf("superseded address: %v %v", ok, err)
		}
	})
}

func TestOutboxHeldUntilBookingDecision(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, w, update := outboxFixture(t, ctx, db, true)
		now := update.StartedAt.Add(time.Second)
		nextDelivery(t, ctx, db, "other", now, false)
		slot, err := db.BookableWatchSlot(ctx, w.ID, update.Appointments[0], now)
		if err != nil {
			t.Fatal(err)
		}
		attempt, err := db.ClaimBooking(ctx, user, w, slot, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.ResolveSlotEvents(ctx, w); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "other", now, false)
		if err = db.FinishBooking(ctx, attempt, w, "provider", now); err != nil {
			t.Fatal(err)
		}
		var state string
		if err = db.sql.QueryRowContext(ctx, "SELECT state FROM events WHERE watch_id=$1", w.ID).Scan(&state); err != nil || state != "cancelled" {
			t.Fatalf("held batch after automatic confirmation: %s %v", state, err)
		}
		for _, channel := range []string{"telegram", "other"} {
			c := nextDelivery(t, ctx, db, channel, now, true)
			_, msg, ok, err := db.BeginDelivery(ctx, c, now)
			if err != nil || !ok || msg.Kind != "confirmed" || msg.Booking.AttemptKey != "" || msg.Booking.ID != attempt.ID {
				t.Fatalf("wrong confirmation: %v %v %q", ok, err, msg.Kind)
			}
			if err = db.FinishDelivery(ctx, c, delivery.Result{Outcome: delivery.Accepted}, now); err != nil {
				t.Fatal(err)
			}
			nextDelivery(t, ctx, db, channel, now.Add(time.Hour), false)
			due := now.Add(6 * time.Hour)
			c = nextDelivery(t, ctx, db, channel, due, true)
			if _, msg, ok, err := db.BeginDelivery(ctx, c, due); !ok || err != nil || msg.Kind != "day" {
				t.Fatalf("missing day reminder %v %v %q", ok, err, msg.Kind)
			}
			if err = db.FinishDelivery(ctx, c, delivery.Result{Outcome: delivery.Accepted}, due); err != nil {
				t.Fatal(err)
			}
		}
		// Toggling reminders recreates timers, never already accepted deliveries.
		for _, on := range []bool{false, true} {
			if _, err = db.SetBookingReminders(ctx, user.ID, attempt.ID, on, now); err != nil {
				t.Fatal(err)
			}
			for _, channel := range []string{"telegram", "other"} {
				nextDelivery(t, ctx, db, channel, now.Add(6*time.Hour), false)
				nextDelivery(t, ctx, db, channel, now.Add(28*time.Hour), on)
			}
		}
	})
}

func TestOutboxReconnectEpisode(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		for _, channel := range []string{"telegram", "other"} {
			c := nextDelivery(t, ctx, db, channel, now, true)
			if _, _, ok, err := db.BeginDelivery(ctx, c, now); err != nil || !ok {
				t.Fatalf("initial batch: %v %v", ok, err)
			}
			if err := db.FinishDelivery(ctx, c, delivery.Result{Outcome: delivery.Accepted}, now); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := db.BeginLuxMedReconnectForMode(ctx, user); err != nil {
				t.Fatal(err)
			}
		}
		nextDelivery(t, ctx, db, "telegram", now, false)
		c := nextDelivery(t, ctx, db, "other", now, true)
		nextDelivery(t, ctx, db, "other", now, false)
		if err := db.ResolveLuxMedReconnectForMode(ctx, user, false); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, c, now); err != nil || ok {
			t.Fatalf("resolved episode: %v %v", ok, err)
		}
		if err := db.BeginLuxMedReconnectForMode(ctx, user); err != nil {
			t.Fatal(err)
		}
		fresh := nextDelivery(t, ctx, db, "other", now, true)
		if _, msg, ok, err := db.BeginDelivery(ctx, fresh, now); err != nil || !ok || msg.Kind != delivery.ReconnectRequired || fresh.EventID == c.EventID {
			t.Fatalf("fresh episode: %v %v %s", ok, err, msg.Kind)
		}
		if err := db.FinishDelivery(ctx, fresh, delivery.Result{Outcome: delivery.Accepted}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.BeginLuxMedReconnectForMode(ctx, user); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "other", now, false)
		nextDelivery(t, ctx, db, "telegram", now, false)
	})
}

func TestOutboxOwnershipAndRevocation(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		_, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		second, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 43, TelegramChatID: 43, Status: model.UserStatusActive})
		if err != nil {
			t.Fatal(err)
		}
		c := nextDelivery(t, ctx, db, "other", now, true)
		if _, err = db.sql.ExecContext(ctx, `INSERT INTO deliveries(event_id,destination_id,user_id,destination_revision,status,next_at)
 SELECT $1,id,user_id,revision,'ready',$2 FROM destinations WHERE user_id=$3`, c.EventID, now, second.ID); err == nil {
			t.Fatal("mixed event and destination ownership")
		}
		if _, err = db.sql.ExecContext(ctx, "UPDATE users SET status='blocked' WHERE id<>$1", second.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, c, now); err != nil || ok {
			t.Fatalf("blocked recipient: %v %v", ok, err)
		}
	})
}

func TestOutboxWithdrawnAndReappeared(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		c := nextDelivery(t, ctx, db, "other", now, true)
		// SQLite compares timestamps at millisecond precision. Place the empty
		// poll strictly after last_seen_at, even on a fast in-memory backend.
		missing := update
		missing.Appointments = nil
		missing.StartedAt = now
		if _, err := db.SaveSearchHistory(ctx, user, missing); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, c, now); err != nil || ok {
			t.Fatalf("withdrawn slot: %v %v", ok, err)
		}
		update.StartedAt = time.Now()
		if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
			t.Fatal(err)
		}
		fresh := nextDelivery(t, ctx, db, "other", now, true)
		if _, msg, ok, err := db.BeginDelivery(ctx, fresh, now); err != nil || !ok || len(msg.Slots) != 1 || fresh.EventID == c.EventID {
			t.Fatalf("reappearance: %v %v", ok, err)
		}
		if err := db.FinishDelivery(ctx, fresh, delivery.Result{Outcome: delivery.Accepted}, now); err != nil {
			t.Fatal(err)
		}
		missing.StartedAt = now
		if _, err := db.SaveSearchHistory(ctx, user, missing); err != nil {
			t.Fatal(err)
		}
		update.StartedAt = time.Now()
		if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "other", now, false)
		missing.StartedAt = now
		missing.RenotifyAt = now.Add(time.Hour)
		if _, err := db.SaveSearchHistory(ctx, user, missing); err != nil {
			t.Fatal(err)
		}
		update.StartedAt = time.Now()
		if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "other", now.Add(2*time.Hour), true)
	})
}

type testSender func(context.Context, delivery.Destination, delivery.Message) delivery.Result

func (s testSender) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	return s(ctx, to, msg)
}

func TestOutboxSlowSenderDoesNotStarveOtherChannels(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		_, _, _ = outboxFixture(t, ctx, db, false)
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		slow := make(chan struct{})
		fast := make(chan struct{})
		d := delivery.New(db, map[delivery.Route]delivery.Sender{
			{Channel: "telegram", Instance: "default"}: testSender(func(ctx context.Context, _ delivery.Destination, _ delivery.Message) delivery.Result {
				close(slow)
				<-ctx.Done()
				return delivery.Result{Outcome: delivery.Unknown}
			}),
			{Channel: "other", Instance: "default"}: testSender(func(ctx context.Context, _ delivery.Destination, _ delivery.Message) delivery.Result {
				select {
				case <-slow:
					close(fast)
				case <-ctx.Done():
				}
				return delivery.Result{Outcome: delivery.Accepted}
			}),
		})
		done := make(chan struct{})
		go func() { defer close(done); d.Run(ctx, func(err error) { t.Error(err) }) }()
		select {
		case <-fast:
		case <-ctx.Done():
			t.Error("independent route stalled")
		}
		cancel()
		<-done
		var count int
		if err := db.sql.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM deliveries WHERE status IN ('accepted','unknown')").Scan(&count); err != nil || count != 2 {
			t.Fatalf("lost outcomes at shutdown: %d %v", count, err)
		}
	})
}

func TestHeldBatchSurvivesRestartAndUnknownOutcome(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, w, update := outboxFixture(t, ctx, db, true)
		now := update.StartedAt.Add(time.Second)
		slot, err := db.BookableWatchSlot(ctx, w.ID, update.Appointments[0], now)
		if err != nil {
			t.Fatal(err)
		}
		attempt, err := db.ClaimBooking(ctx, user, w, slot, true)
		if err != nil {
			t.Fatal(err)
		}
		restarted := &DB{postgres: db.postgres, sql: &guardedDB{DB: db.sql.DB, postgres: db.postgres}}
		check := func(want string) {
			t.Helper()
			if err := restarted.ResolveSlotEvents(ctx, w); err != nil {
				t.Fatal(err)
			}
			var state string
			if err := db.sql.QueryRowContext(ctx, "SELECT state FROM events WHERE watch_id=$1", w.ID).Scan(&state); err != nil || state != want {
				t.Fatalf("expected %s, got %s: %v", want, state, err)
			}
		}
		check("held")
		if err = db.FinishBooking(ctx, attempt, w, "", now); err != nil {
			t.Fatal(err)
		}
		check("held")
		if err = restarted.PurgeOutbox(ctx, now.Add(25*time.Hour)); err != nil {
			t.Fatal(err)
		}
		check("cancelled")
		if held, err := db.AutoBookingHeld(ctx, w.ID, now.Add(25*time.Hour)); err != nil || !held {
			t.Fatalf("notification expiry dropped booking guard: %v", err)
		}
		if err = db.FinishBooking(ctx, attempt, w, "confirmed-late", now.Add(25*time.Hour)); err != nil {
			t.Fatal(err)
		}
		check("cancelled")
		if booking, err := db.BookingBySlot(ctx, user.ID, slot.ID); err != nil || booking.Status != "confirmed" {
			t.Fatalf("lost late outcome: %v", err)
		}
	})
}

func TestCompleteSearchRestoresExpiredHeldSlots(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, watch, update := newOutboxSearch(t, ctx, db, true)
		now := time.Now().UTC()
		update.Complete = false
		update.Appointments = []model.Appointment{
			{Fingerprint: "still available", DateTime: now.Add(48 * time.Hour)},
			{Fingerprint: "withdrawn", DateTime: now.Add(50 * time.Hour)},
		}
		save := func() {
			t.Helper()
			if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
				t.Fatal(err)
			}
		}
		update.StartedAt = now.Add(-25 * time.Hour)
		save()
		if err := db.PurgeOutbox(ctx, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.ExecContext(ctx, "INSERT INTO destinations(user_id,channel,instance,address,verified_at) VALUES($1,'late','default','private',$2)", user.ID, now); err != nil {
			t.Fatal(err)
		}
		update.StartedAt = now
		save()
		nextDelivery(t, ctx, db, "telegram", now, false)
		// Move the last sighting outside SQLite's millisecond precision.
		if _, err := db.sql.ExecContext(ctx, "UPDATE appointment_history SET last_seen_at=$1 WHERE watch_id=$2", now.Add(-time.Hour), watch.ID); err != nil {
			t.Fatal(err)
		}
		update.StartedAt = time.Now().UTC()
		update.Complete = true
		update.Appointments = update.Appointments[:1]
		save()
		at := now.Add(time.Second)
		nextDelivery(t, ctx, db, "telegram", at, false)
		if err := db.ResolveSlotEvents(ctx, watch); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "late", at, false)
		for _, channel := range []string{"telegram", "other"} {
			claim := nextDelivery(t, ctx, db, channel, at, true)
			_, msg, ok, err := db.BeginDelivery(ctx, claim, at)
			if err != nil || !ok || len(msg.Slots) != 1 || msg.Slots[0].Fingerprint != "still available" {
				t.Fatalf("refreshed batch: slots=%d send=%t err=%v", len(msg.Slots), ok, err)
			}
			if err := db.FinishDelivery(ctx, claim, delivery.Result{Outcome: delivery.Unknown}, at); err != nil {
				t.Fatal(err)
			}
		}
		save()
		if err := db.ResolveSlotEvents(ctx, watch); err != nil {
			t.Fatal(err)
		}
		for _, channel := range []string{"telegram", "other", "late"} {
			nextDelivery(t, ctx, db, channel, at, false)
		}
	})
}
