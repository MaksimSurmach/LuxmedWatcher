package miniapp

import (
	"errors"
	"net/http"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

type bookingInput struct {
	ConfigVersion int64
	ID            int64
	Enabled       bool
}

func readBookingInput(w http.ResponseWriter, r *http.Request) (bookingInput, bool) {
	var input bookingInput
	if !decodeDashboard(w, r, &input) {
		return input, false
	}
	if input.ID <= 0 {
		reply(w, http.StatusBadRequest, nil)
		return input, false
	}
	return input, true
}

// Only read the committed attempt. Losing an HTTP response must not resubmit it.
func (d *dashboard) bookingStatus(w http.ResponseWriter, r *http.Request, user domain.User) {
	input, ok := readBookingInput(w, r)
	if !ok {
		return
	}
	visit, err := d.personal.BookingBySlot(r.Context(), user.ID, input.ID)
	dashboardResult(w, visit, err)
}

func (d *dashboard) book(w http.ResponseWriter, r *http.Request, user domain.User) {
	input, ok := readBookingInput(w, r)
	if !ok {
		return
	}
	visit, _, err := core.BookSlot(r.Context(), d.runner, user, input.ID)
	switch {
	case errors.Is(err, portal.ErrSlotTaken):
		reply(w, http.StatusOK, map[string]string{"Status": "taken"})
	case errors.Is(err, portal.ErrBookingInPortal):
		reply(w, http.StatusOK, map[string]string{"Status": "portal"})
	case errors.Is(err, portal.ErrBookingUnknown):
		reply(w, http.StatusOK, map[string]string{"Status": "unknown"})
	case errors.Is(err, portal.ErrNoAccount):
		dashboardResult(w, nil, portal.ErrAuthentication)
	default:
		dashboardResult(w, visit, err)
	}
}

func (d *dashboard) autoBook(w http.ResponseWriter, r *http.Request, user domain.User) {
	input, ok := readBookingInput(w, r)
	if ok {
		dashboardResult(w, nil, d.watchService().SetAutoBook(r.Context(), user, input.ID, input.ConfigVersion, input.Enabled))
	}
}

func (d *dashboard) reminders(w http.ResponseWriter, r *http.Request, user domain.User) {
	input, ok := readBookingInput(w, r)
	if ok {
		visit, err := core.UpdateReminders(r.Context(), d.personal, user, input.ID, input.Enabled)
		dashboardResult(w, visit, err)
	}
}
