package miniapp

import (
	"crypto/rand"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
)

const maxHistoryViews = 128

type historyView struct {
	userID    int64
	scope     string // empty for legacy history, filters and version for schedule
	expiresAt time.Time
	ids       []int64
	entries   []core.ScheduleEntry
}

// historyViews retains bounded, immutable slot orders. Status and visibility
// still come from the database on each request.
type historyViews struct {
	mu    sync.Mutex
	views map[string]historyView
}

func (h *historyViews) save(userID int64, now time.Time, ids []int64) string {
	return h.put(historyView{userID: userID, expiresAt: now.Add(dashboardSessionLifetime), ids: ids}, now)
}

// saveSchedule binds a schedule order to its owner, filters and watch version.
func (h *historyViews) saveSchedule(userID int64, scope string, now time.Time, entries []core.ScheduleEntry) string {
	return h.put(historyView{userID: userID, scope: scope, expiresAt: now.Add(dashboardSessionLifetime), entries: entries}, now)
}

func (h *historyViews) put(view historyView, now time.Time) string {
	token := rand.Text()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.views == nil {
		h.views = make(map[string]historyView)
	}
	var oldestToken string
	var oldest time.Time
	for key, view := range h.views {
		if !now.Before(view.expiresAt) {
			delete(h.views, key)
		} else if oldestToken == "" || view.expiresAt.Before(oldest) {
			oldestToken, oldest = key, view.expiresAt
		}
	}
	if len(h.views) >= maxHistoryViews {
		delete(h.views, oldestToken)
	}
	h.views[token] = view
	return token
}

func (h *historyViews) load(token string, userID int64, now time.Time) ([]int64, bool) {
	view, ok := h.get(token, userID, "", now)
	return view.ids, ok
}

func (h *historyViews) loadSchedule(token string, userID int64, scope string, now time.Time) ([]core.ScheduleEntry, bool) {
	view, ok := h.get(token, userID, scope, now)
	return view.entries, ok && scope != ""
}

func (h *historyViews) get(token string, userID int64, scope string, now time.Time) (historyView, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	view, ok := h.views[token]
	if !ok || view.userID != userID || view.scope != scope {
		return historyView{}, false
	}
	if !now.Before(view.expiresAt) {
		delete(h.views, token)
		return historyView{}, false
	}
	return view, true
}
