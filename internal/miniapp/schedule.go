package miniapp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

type scheduleResponse struct {
	AsOf            string
	SelectedWatchID int64
	ConfigVersion   int64
	Revision        string
	TotalUnique     int
	WatchCounts     []core.ScheduleCount
	Matched         core.ScheduleMatched
	Days            []historyDay
	Doctors         []core.ScheduleDoctor
	Facilities      []core.ScheduleFacility
	Slots           []core.Slot
	More            bool
	Next            *dashboardHistoryCursor `json:",omitempty"`
}

// scheduleRevision lets a client revalidate previously loaded pages without
// fetching all of them. A replacement can leave both counts and page one intact.
func scheduleRevision(entries []core.ScheduleEntry) string {
	hash := sha256.New()
	var id [8]byte
	for _, entry := range entries {
		binary.BigEndian.PutUint64(id[:], uint64(entry.ID))
		hash.Write(id[:])
		hash.Write([]byte(entry.Day))
	}
	return base64.RawURLEncoding.EncodeToString(hash.Sum(nil))
}

// schedule reads one owned watch for the interactive dashboard only. Counts
// are recomputed on every request; a continuation pages its original order
// and is rejected when the owner, filters or watch version changed.
func (d *dashboard) schedule(w http.ResponseWriter, r *http.Request, user domain.User) {
	start := time.Now()
	outcome, size := "invalid", 0
	if logger := d.cfg.Logger; logger != nil {
		defer func() {
			logger.DebugContext(r.Context(), "schedule", "outcome", outcome, "slots", size, "duration_ms", time.Since(start).Milliseconds())
		}()
	}
	var input struct {
		core.ScheduleFilter
		After *dashboardHistoryCursor
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	if !input.Valid() || input.After != nil &&
		(input.WatchID == 0 || input.After.View == "" || len(input.After.View) > 64 || input.After.Offset <= 0) {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	ctx, now := r.Context(), time.Now()
	outcome = "read_error"
	owned, index, err := d.personal.ScheduleIndex(ctx, user.ID, now)
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	outcome = "selection_error"
	view, err := core.BuildSchedule(index, owned, input.ScheduleFilter)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	filter := input.ScheduleFilter
	filter.WatchID = view.SelectedWatchID
	scope := filter.Scope(view.ConfigVersion)
	entries, offset, token := view.Entries, 0, ""
	if input.After != nil {
		outcome = "stale_cursor"
		var ok bool
		entries, ok = d.historyViews.loadSchedule(input.After.View, user.ID, scope, now)
		if !ok || input.After.Offset >= len(entries) {
			reply(w, http.StatusNotFound, nil)
			return
		}
		offset, token = input.After.Offset, input.After.View
	}
	rows, offset := view.Page(entries, offset)
	if input.After != nil && len(rows) == 0 {
		// Every remaining slot disappeared. Let the client reload the first page.
		reply(w, http.StatusNotFound, nil)
		return
	}
	result := scheduleResponse{
		AsOf: now.UTC().Format(time.RFC3339), SelectedWatchID: view.SelectedWatchID, TotalUnique: view.TotalUnique,
		ConfigVersion: view.ConfigVersion, Revision: scheduleRevision(view.Entries),
		WatchCounts: view.WatchCounts, Matched: view.Matched, Days: view.Days, Doctors: view.Doctors,
		Facilities: view.Facilities, Slots: make([]core.Slot, 0, len(rows)), More: offset < len(entries),
	}
	if result.More {
		if token == "" {
			token = d.historyViews.saveSchedule(user.ID, scope, now, entries)
		}
		result.Next = &dashboardHistoryCursor{View: token, Offset: offset}
	}
	d.cfg.Ratings.Enrich(ctx, user, rows)
	for _, row := range rows {
		result.Slots = append(result.Slots, core.DisplaySlot(row))
	}
	outcome, size = "ok", len(rows)
	reply(w, http.StatusOK, result)
}
