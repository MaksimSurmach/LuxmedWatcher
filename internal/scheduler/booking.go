package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
)

var errAutoBooked = errors.New("watch completed by automatic booking")

type appointmentBooker interface {
	BookAppointment(context.Context, domain.Appointment) (string, error)
}

func (r *Runner) BookSlot(ctx context.Context, user domain.User, slotID int64) (domain.Booking, bool, error) {
	var state *accountCheck
	for {
		var done <-chan struct{}
		state, done = r.acquireAccount(user.ID, false)
		if state != nil {
			break
		}
		select {
		case <-done:
		case <-ctx.Done():
			return domain.Booking{}, false, luxmed.ErrBrowserBusy
		}
	}
	defer r.releaseAccount(state)
	previous, err := r.db.BookingBySlot(ctx, user.ID, slotID)
	if err == nil {
		return previous, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Booking{}, false, err
	}
	if time.Now().Before(state.retryAfter) {
		return domain.Booking{}, false, luxmed.ErrUnavailable
	}
	select {
	case r.capacity <- struct{}{}:
		defer func() { <-r.capacity }()
	case <-ctx.Done():
		return domain.Booking{}, false, ctx.Err()
	}

	items, err := r.db.HistoryByIDs(ctx, user.ID, time.Now(), []int64{slotID})
	if err != nil {
		return domain.Booking{}, false, err
	}
	if len(items) != 1 {
		return domain.Booking{}, false, luxmed.ErrSlotTaken
	}
	slot := items[0]
	watch, err := r.db.Watch(ctx, slot.WatchID)
	if err != nil {
		return domain.Booking{}, false, err
	}
	state.useCredentialRevision(user.CredentialRevision)
	client, account, err := r.searchClient(ctx, user, state)
	if err != nil {
		r.noteAccessFailure(state, err)
		return domain.Booking{}, false, err
	}

	// Confirm the original slot against a fresh response for its date and clinic.
	day := slot.DateTime.In(luxmed.Location())
	search := watch
	search.DateFrom, search.DateTo = &day, &day
	if slot.FacilityID > 0 {
		search.FacilityIDs = []int{slot.FacilityID}
	}
	if slot.DoctorID > 0 {
		search.DoctorID = &slot.DoctorID
	}
	searchedAt := time.Now()
	result, err := client.SearchAppointments(ctx, search)
	r.noteAccessFailure(state, err)
	if err != nil && (!errors.Is(err, luxmed.ErrPartialResults) || errors.Is(err, luxmed.ErrUnavailable) || errors.Is(err, luxmed.ErrAuthentication)) {
		return domain.Booking{}, false, r.recordPasswordAccessFailure(ctx, state, account, err)
	}
	for _, fresh := range result.Appointments {
		if fresh.Fingerprint == slot.Fingerprint || fresh.LegacyFingerprint == slot.Fingerprint &&
			domain.NormalizeAppointmentAddress(fresh.Address) == domain.NormalizeAppointmentAddress(slot.Address) {
			visit, existing, err := r.bookSlot(ctx, user, watch, slot, fresh, client, state, false)
			return visit, existing, r.recordPasswordAccessFailure(ctx, state, account, err)
		}
	}
	if err != nil {
		return domain.Booking{}, false, err
	}
	if result.Checked {
		if err := r.db.WithdrawSlot(ctx, user, watch, slot, searchedAt); err != nil {
			return domain.Booking{}, false, err
		}
	}
	return domain.Booking{}, false, luxmed.ErrSlotTaken
}

func (r *Runner) bookSlot(ctx context.Context, user domain.User, watch domain.Watch, slot domain.AppointmentHistory, fresh domain.Appointment, client luxmed.Client, state *accountCheck, automatic bool) (domain.Booking, bool, error) {
	booker, ok := client.(appointmentBooker)
	if !ok || len(fresh.BookingDetails) == 0 {
		return domain.Booking{}, false, luxmed.ErrBookingInPortal
	}
	slot.Fingerprint = fresh.Fingerprint
	if !automatic {
		portal, err := r.db.BookingNeedsPortal(ctx, user.ID, slot.Fingerprint)
		if err != nil {
			return domain.Booking{}, false, err
		}
		if portal {
			return domain.Booking{}, false, luxmed.ErrBookingInPortal
		}
	}
	booking, err := r.db.ClaimBooking(ctx, user, watch, slot, automatic)
	if errors.Is(err, sql.ErrNoRows) {
		existing, err := r.db.BookingByFingerprint(ctx, user.ID, slot.Fingerprint)
		return existing, err == nil, err
	}
	if err != nil {
		return domain.Booking{}, false, err
	}

	id, bookErr := booker.BookAppointment(ctx, fresh)
	r.noteAccessFailure(state, bookErr)
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	switch {
	case errors.Is(bookErr, luxmed.ErrBookingUnknown) || bookErr == nil:
		if err := r.db.FinishBooking(record, booking, watch, id, time.Now().UTC()); err != nil {
			return domain.Booking{}, false, errors.Join(luxmed.ErrBookingUnknown, err)
		}
		if id == "" {
			booking.Status = "unknown"
		} else {
			booking.Status, booking.Reminders = "confirmed", automatic
		}
		return booking, false, nil
	default:
		rejection := storage.BookingRetryable
		switch {
		case errors.Is(bookErr, luxmed.ErrSlotTaken):
			rejection = storage.BookingSlotTaken
		case errors.Is(bookErr, luxmed.ErrPortalOnlySlot):
			rejection = storage.BookingRequiresPortal
		}
		return domain.Booking{}, false, errors.Join(bookErr, r.db.RejectBooking(record, booking, rejection))
	}
}

func (r *Runner) autoBook(ctx context.Context, user domain.User, watch domain.Watch, slots []domain.Appointment, client luxmed.Client, state *accountCheck) error {
	if !watch.AutoBook || len(slots) == 0 {
		return nil
	}
	if held, err := r.db.AutoBookingHeld(ctx, watch.ID, time.Now()); err != nil || held {
		return err
	}
	attempts := 0
	for _, fresh := range slots {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 25*time.Second {
			break
		}
		if len(fresh.BookingDetails) == 0 || !fresh.DateTime.After(time.Now()) {
			continue
		}
		slot, err := r.db.BookableWatchSlot(ctx, watch.ID, fresh, time.Now())
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		attempts++
		booking, existing, err := r.bookSlot(ctx, user, watch, slot, fresh, client, state, true)
		if errors.Is(err, luxmed.ErrSlotTaken) || errors.Is(err, luxmed.ErrBookingInPortal) {
			if attempts >= 3 {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		if booking.Status == "confirmed" && !existing {
			return errAutoBooked
		}
		if booking.Status != "confirmed" || attempts >= 3 {
			break
		}
	}
	return nil
}

type bookingNotifier interface {
	NotifyBooking(context.Context, domain.User, domain.Booking, string) error
}

func (s *Scheduler) deliverBookingMessages(ctx context.Context) {
	notifier, ok := s.runner.notifier.(bookingNotifier)
	if !ok {
		return
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		for range 10 {
			if err := s.deliverBookingMessage(ctx, notifier); err != nil {
				if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
					s.logger.Warn("deliver booking message", slog.Any("error", err))
				}
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Scheduler) deliverBookingMessage(ctx context.Context, notifier bookingNotifier) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	m, err := s.db.ClaimBookingMessage(ctx, time.Now())
	if err != nil {
		return err
	}
	user, err := s.db.UserByID(ctx, m.Booking.UserID)
	if err != nil {
		return err
	}
	if user.IsActive() && user.TelegramChatID > 0 && user.TelegramChatID == user.TelegramUserID {
		if err := notifier.NotifyBooking(ctx, user, m.Booking, m.Kind); err != nil {
			return err
		}
	}
	record, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return s.db.MarkBookingMessageSent(record, m)
}
