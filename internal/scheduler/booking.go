package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

var errAutoBooked = errors.New("watch completed by automatic booking")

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
			return domain.Booking{}, false, portal.ErrBrowserBusy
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
		return domain.Booking{}, false, portal.ErrUnavailable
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
		return domain.Booking{}, false, portal.ErrSlotTaken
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
	day := slot.DateTime.In(model.Location())
	search := watch
	search.DateFrom, search.DateTo, search.NextDays = &day, &day, 0
	if slot.FacilityID > 0 {
		search.FacilityMode = domain.FacilityModeSelected
		search.FacilityIDs = []int{slot.FacilityID}
	}
	if slot.DoctorID > 0 {
		search.DoctorMode = domain.DoctorModeExact
		search.DoctorID = &slot.DoctorID
	}
	searchedAt := time.Now()
	result, err := client.SearchAppointments(ctx, search)
	r.noteAccessFailure(state, err)
	if err != nil && (!errors.Is(err, portal.ErrPartialResults) || errors.Is(err, portal.ErrUnavailable) || errors.Is(err, portal.ErrAuthentication)) {
		return domain.Booking{}, false, r.recordPasswordAccessFailure(ctx, state, account, err)
	}
	for _, fresh := range result.Appointments {
		if matchesBookingSlot(slot, fresh) {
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
	return domain.Booking{}, false, portal.ErrSlotTaken
}

// A legacy fingerprint may identify the same provider at multiple
// addresses. Match it only for the location the user actually saw.
func matchesBookingSlot(slot domain.AppointmentHistory, fresh domain.Appointment) bool {
	return fresh.Fingerprint != "" && (fresh.Fingerprint == slot.Fingerprint ||
		fresh.LegacyFingerprint != "" && fresh.LegacyFingerprint == slot.Fingerprint &&
			domain.NormalizeAppointmentAddress(fresh.Address) == domain.NormalizeAppointmentAddress(slot.Address))
}

func (r *Runner) bookSlot(ctx context.Context, user domain.User, watch domain.Watch, slot domain.AppointmentHistory, fresh domain.Appointment, client portal.Client, state *accountCheck, automatic bool) (domain.Booking, bool, error) {
	booker, ok := client.(portal.Booker)
	if !ok || len(fresh.BookingDetails) == 0 {
		return domain.Booking{}, false, portal.ErrBookingInPortal
	}
	slot.Fingerprint, slot.LegacyFingerprint = fresh.Fingerprint, fresh.LegacyFingerprint
	if !automatic {
		requiresPortal, err := r.db.BookingNeedsPortal(ctx, user.ID, slot.Fingerprint)
		if err != nil {
			return domain.Booking{}, false, err
		}
		if requiresPortal {
			return domain.Booking{}, false, portal.ErrBookingInPortal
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
	// Only explicit evidence that no booking was made can release the claim.
	// A generic timeout or conflicting ID and error must never cause a retry.
	if id == "" && !errors.Is(bookErr, portal.ErrBookingUnknown) &&
		(errors.Is(bookErr, portal.ErrBookingNotSent) || errors.Is(bookErr, portal.ErrSlotTaken) || errors.Is(bookErr, portal.ErrBookingInPortal)) {
		rejection := store.BookingRetryable
		switch {
		case errors.Is(bookErr, portal.ErrSlotTaken):
			rejection = store.BookingSlotTaken
		case errors.Is(bookErr, portal.ErrPortalOnlySlot):
			rejection = store.BookingRequiresPortal
		}
		return domain.Booking{}, false, errors.Join(bookErr, r.db.RejectBooking(record, booking, rejection))
	}
	if bookErr != nil || strings.TrimSpace(id) == "" {
		id = ""
	}
	if err := r.db.FinishBooking(record, booking, watch, id, time.Now().UTC()); err != nil {
		return domain.Booking{}, false, errors.Join(portal.ErrBookingUnknown, err)
	}
	if r.dispatcher != nil {
		r.dispatcher.Wake()
	}
	if id == "" {
		booking.Status = "unknown"
	} else {
		booking.Status, booking.Reminders = "confirmed", automatic
	}
	return booking, false, nil
}

func (r *Runner) autoBook(ctx context.Context, user domain.User, watch domain.Watch, slots []domain.Appointment, client portal.Client, state *accountCheck) error {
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
		if !matchesBookingSlot(slot, fresh) {
			continue
		}
		attempts++
		booking, existing, err := r.bookSlot(ctx, user, watch, slot, fresh, client, state, true)
		if errors.Is(err, portal.ErrSlotTaken) || errors.Is(err, portal.ErrBookingInPortal) {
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
