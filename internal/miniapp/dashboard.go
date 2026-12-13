package miniapp

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/procedures"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

const dashboardPrefix = "/api/dashboard/"

type DashboardConfig struct {
	Ratings         *ratings.Service
	Origin          string
	BotID           int64
	MinimumInterval time.Duration
	DefaultInterval time.Duration
	SyncAppMenu     func(context.Context, int64)
	// WebAuth enables Telegram-independent sign-in. Leave nil to keep Telegram only.
	WebAuth WebAuthenticator
	// ResolveIdentity maps a verified web identity to an account. Return
	// ErrUnknownIdentity or sql.ErrNoRows for identities without an account.
	ResolveIdentity func(ctx context.Context, issuer, subject string) (domain.User, error)
	// ProfileKey selects the user's browser profile. Nil uses the Telegram user ID.
	ProfileKey func(user domain.User) int64
}

type dashboard struct {
	restricted   bool
	cfg          DashboardConfig
	key          ed25519.PublicKey
	sessions     sessions
	historyViews historyViews
	directoryMu  sync.Mutex
	directories  map[int64][]providerDirectory
	db           ControlStore
	personal     dashboardActions
	browsers     map[int64]*luxmed.Browser
	connect      func(context.Context, int64) (string, error)
	runner       *scheduler.Runner
	checkAccount func(context.Context, domain.User) (scheduler.BrowserSessionCheck, error)
	saveLogin    func(context.Context, domain.User, luxmed.Credentials, string) error
}

func Dashboard(
	cfg DashboardConfig,
	db DashboardStore,
	browsers map[int64]*luxmed.Browser,
	app *viewer.Client,
	runner *scheduler.Runner,
) http.Handler {
	normalizeWebAuth(&cfg)
	d := &dashboard{
		cfg: cfg, key: productionKey(), sessions: newSessions(), db: db, personal: db, browsers: browsers,
		connect: app.Link, runner: runner, saveLogin: runner.SaveCredentialsForAttempt, checkAccount: runner.CheckBrowserSession,
	}
	return d.handler()
}

func (d *dashboard) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+dashboardPrefix+"auth", d.authorizeTelegram(func(w http.ResponseWriter, _ *http.Request, user domain.User) {
		reply(w, http.StatusOK, map[string]string{"token": d.sessions.issue(user.TelegramUserID, time.Now())})
	}))
	mux.HandleFunc("POST "+dashboardPrefix+"load", d.authorize(d.load))
	mux.HandleFunc("POST "+dashboardPrefix+"history", d.authorize(d.history))
	mux.HandleFunc("POST "+dashboardPrefix+"cities", d.authorize(d.cities))
	mux.HandleFunc("POST "+dashboardPrefix+"procedures", d.authorize(d.procedures))
	mux.HandleFunc("POST "+dashboardPrefix+"procedure-picks", d.authorize(d.procedurePicks))
	mux.HandleFunc("POST "+dashboardPrefix+"providers", d.authorize(d.providers))
	mux.HandleFunc("POST "+dashboardPrefix+"doctor-rating", d.authorize(d.doctorRating))
	mux.HandleFunc("POST "+dashboardPrefix+"settings", d.authorize(d.settings))
	mux.HandleFunc("POST "+dashboardPrefix+"watch", d.authorize(d.saveWatch))
	mux.HandleFunc("POST "+dashboardPrefix+"status", d.authorize(d.status))
	if d.runner != nil {
		mux.HandleFunc("POST "+dashboardPrefix+"check", dashboardDeadline(d.authorize(d.check)))
		mux.HandleFunc("POST "+dashboardPrefix+"book", dashboardDeadline(d.authorize(d.book)))
		mux.HandleFunc("POST "+dashboardPrefix+"autobook", d.authorize(d.autoBook))
		mux.HandleFunc("POST "+dashboardPrefix+"reminders", d.authorize(d.reminders))
	}
	mux.HandleFunc("POST "+dashboardPrefix+"credentials", dashboardDeadline(d.authorize(d.saveCredentials)))
	mux.HandleFunc("POST "+dashboardPrefix+"forget-credentials", d.authorize(d.forgetCredentials))
	mux.HandleFunc("POST "+dashboardPrefix+"account", dashboardDeadline(d.authorize(d.account)))
	mux.HandleFunc("POST "+dashboardPrefix+"connect", d.browserLogin)
	mux.HandleFunc("POST "+dashboardPrefix+"resume-viewer", d.authorize(d.resumeViewer))
	mux.HandleFunc("POST "+dashboardPrefix+"viewer-access", d.viewerAccess)
	d.webRoutes(mux)
	return mux
}

// Leave room in the gateway's write deadline for the response.
func dashboardDeadline(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 17*time.Second)
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

type dashboardAction func(http.ResponseWriter, *http.Request, domain.User)

func (d *dashboard) authorize(action dashboardAction) http.HandlerFunc {
	bearer := d.withUser(action, func(r *http.Request) (int64, bool) {
		return d.sessions.verify(r.Header.Get("Authorization"), time.Now())
	})
	web := d.authorizeWeb(action)
	return func(w http.ResponseWriter, r *http.Request) {
		if d.usesWebSession(r) {
			web(w, r)
			return
		}
		bearer(w, r)
	}
}

// recentTelegram requires fresh Telegram init data for viewer operations. Web
// sessions already proved themselves with the session cookie.
func (d *dashboard) recentTelegram(r *http.Request, user domain.User) bool {
	return isWebRequest(r) || user.TelegramUserID != 0 &&
		authorizedUserWithMaxAge(r.Header.Get("X-Telegram-Init-Data"), d.cfg.BotID, user.TelegramUserID, time.Now(), dashboardSessionLifetime+5*time.Minute, d.key)
}

func (d *dashboard) authorizeTelegram(action dashboardAction) http.HandlerFunc {
	return d.withUser(action, func(r *http.Request) (int64, bool) {
		return verifiedTelegramID(r.Header.Get("X-Telegram-Init-Data"), d.cfg.BotID, time.Now(), 5*time.Minute, d.key)
	})
}

func (d *dashboard) withUser(action dashboardAction, identity func(*http.Request) (int64, bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != d.cfg.Origin {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		id, ok := identity(r)
		if !ok {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		user, err := d.db.UserByTelegramID(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (!user.IsActive() || d.browsers[d.profileKey(user)] == nil) {
			reply(w, http.StatusForbidden, nil)
			return
		}
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		action(w, r, user)
	}
}

type dashboardHistory struct {
	Rating   *domain.DoctorRating `json:",omitempty"`
	ID       int64
	WatchID  int64
	DateTime time.Time
	Service  string
	Doctor   string
	Facility string
	Address  string
	Status   domain.HistoryStatus
}

type historyDay struct {
	Date  string
	Count int
}

type dashboardHistoryCursor struct {
	View   string
	Offset int
}

func (d *dashboard) load(w http.ResponseWriter, r *http.Request, user domain.User) {
	watches, access, err := d.db.WatchesWithReconnectState(r.Context(), user.ID)
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	available, err := d.db.AvailableHistoryCount(r.Context(), user.ID, time.Now())
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	bookings, err := d.db.UserBookings(r.Context(), user.ID, time.Now())
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	reply(w, http.StatusOK, struct {
		Ratings                domain.RatingSettings
		Booking                bool
		Bookings               []domain.Booking
		SavedLogin             bool
		HasCredentials         bool
		CredentialRevision     int64
		CredentialSaveRevision int64
		Watches                []domain.Watch
		AvailableSlots         int
		Locale                 string
		CityID                 *int
		CityName               string
		MinimumMinutes         int
		DefaultMinutes         int
		ReconnectRequired      bool
		ReconnectEpisodeID     string `json:",omitempty"`
		ConfirmedUnix          *int64
		AccountStatus          store.LuxMedAccessStatus
	}{user.Ratings, d.runner != nil, bookings, access.SavedLogin, access.HasCredentials, access.CredentialRevision, access.CredentialSaveRevision, watches, available, user.Locale, user.PreferredCityID, user.PreferredCityName,
		int((d.cfg.MinimumInterval + time.Minute - 1) / time.Minute),
		int((d.cfg.DefaultInterval + time.Minute - 1) / time.Minute), access.EpisodeID != "", access.EpisodeID, access.ConfirmedUnix, access.Status})
}

func (d *dashboard) history(w http.ResponseWriter, r *http.Request, user domain.User) {
	const (
		pageSize      = 24
		maxPageOffset = 10_000
	)
	var input struct {
		Day    string
		SlotID int64
		Offset int
		After  *dashboardHistoryCursor
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	if input.SlotID < 0 || (input.SlotID > 0 && input.After != nil) || input.Offset < 0 || input.Offset > maxPageOffset {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	now := time.Now()
	if input.Day != "" && input.Day != "first" {
		if _, err := time.Parse(time.DateOnly, input.Day); err != nil {
			reply(w, http.StatusBadRequest, nil)
			return
		}
	}
	var ids []int64
	var days []historyDay
	selected := input.Day
	view := ""
	offset := input.Offset
	if input.After != nil {
		if input.Day != "" || input.Offset != 0 || input.After.View == "" || input.After.Offset <= 0 {
			reply(w, http.StatusBadRequest, nil)
			return
		}
		view, offset = input.After.View, input.After.Offset
		var ok bool
		ids, ok = d.historyViews.load(view, user.ID, now)
		if !ok || offset >= len(ids) {
			reply(w, http.StatusNotFound, nil)
			return
		}
	} else {
		index, err := d.personal.AvailableHistoryIndex(r.Context(), user.ID, now)
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		byDay := make(map[string][]int64)
		for _, slot := range index {
			date := slot.DateTime.In(luxmed.Location()).Format(time.DateOnly)
			if len(days) == 0 || days[len(days)-1].Date != date {
				days = append(days, historyDay{Date: date})
			}
			days[len(days)-1].Count++
			byDay[date] = append(byDay[date], slot.ID)
			if selected == "" {
				ids = append(ids, slot.ID)
			}
		}
		if selected != "" {
			if len(byDay[selected]) == 0 {
				selected = ""
				if len(days) > 0 {
					selected = days[0].Date
				}
			}
			ids = byDay[selected]
		}
	}
	visible := make([]domain.AppointmentHistory, 0, pageSize+1)
	for len(visible) < pageSize && offset < len(ids) {
		end := min(offset+pageSize-len(visible), len(ids))
		items, err := d.personal.HistoryByIDs(r.Context(), user.ID, now, ids[offset:end])
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		visible = append(visible, items...)
		offset = end
	}
	more := offset < len(ids)
	var next *dashboardHistoryCursor
	if more {
		if view == "" {
			view = d.historyViews.save(user.ID, now, ids)
		}
		next = &dashboardHistoryCursor{View: view, Offset: offset}
	}
	n := len(visible)
	if input.SlotID > 0 {
		// Chat coupons carry the original watch row, even when the list deduplicates overlapping watches.
		items, err := d.personal.HistoryByIDs(r.Context(), user.ID, now, []int64{input.SlotID})
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		if len(items) == 1 && items[0].DateTime.In(luxmed.Location()).Format(time.DateOnly) == selected {
			visible = append(visible, items[0])
		}
	}
	d.cfg.Ratings.Enrich(r.Context(), user, visible)
	slots := make([]dashboardHistory, n)
	for i := range slots {
		slots[i] = historySlot(visible[i])
	}
	var linked *dashboardHistory
	if len(visible) > n {
		slot := historySlot(visible[n])
		linked = &slot
	}
	var bookings *[]domain.Booking
	if input.After == nil && d.runner != nil {
		visits, err := d.db.UserBookings(r.Context(), user.ID, now)
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		bookings = &visits
	}
	reply(w, http.StatusOK, struct {
		Bookings *[]domain.Booking `json:",omitempty"`
		Days     []historyDay      `json:",omitempty"`
		Day      string            `json:",omitempty"`
		Slots    []dashboardHistory
		More     bool
		Next     *dashboardHistoryCursor `json:",omitempty"`
		Linked   *dashboardHistory       `json:",omitempty"`
	}{bookings, days, selected, slots, more, next, linked})
}

func historySlot(item domain.AppointmentHistory) dashboardHistory {
	return dashboardHistory{item.Rating, item.ID, item.WatchID, item.DateTime, item.ServiceName,
		item.DoctorName, item.FacilityName, item.Address, item.Status}
}

func (d *dashboard) cities(w http.ResponseWriter, r *http.Request, user domain.User) {
	ctx := r.Context()
	var input struct{ Refresh bool }
	if !decodeDashboard(w, r, &input) {
		return
	}
	cached, err := d.db.Cities(ctx, 0)
	if err != nil || (!input.Refresh && len(cached) > 0) {
		dashboardResult(w, cached, err)
		return
	}
	err = d.runner.WithLuxMedClient(ctx, user, func(client luxmed.Client) error {
		items, err := client.GetCities(ctx)
		if err != nil {
			return err
		}
		return d.db.ReplaceCityCatalog(ctx, items)
	})
	if err != nil {
		if len(cached) > 0 {
			reply(w, http.StatusOK, cached)
		} else {
			dashboardResult(w, nil, err)
		}
		return
	}
	items, err := d.db.Cities(ctx, 0)
	dashboardResult(w, items, err)
}

type catalogInput struct {
	CityID    int
	ServiceID int
	Query     string
	Offset    int
}

func (d *dashboard) procedures(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input catalogInput
	if !decodeDashboard(w, r, &input) {
		return
	}
	if utf8.RuneCountInString(input.Query) > 80 || input.Offset < 0 || input.Offset > 5000 {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	ctx := r.Context()
	city, err := d.db.City(ctx, input.CityID)
	if err == nil {
		err = d.ensureProcedureCatalog(ctx, user, city)
	}
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	const pageSize = 24
	items, err := procedures.Search(ctx, d.db, city.ID, user.Locale, input.Query, pageSize+1, input.Offset)
	dashboardResult(w, struct {
		Items []domain.Procedure
		More  bool
	}{items[:min(pageSize, len(items))], len(items) > pageSize}, err)
}

type procedurePicks struct {
	PortalIncomplete bool `json:",omitempty"`
	Referred         []domain.Service
	Recent           []domain.Service
	Saved            []domain.Service
	Popular          []domain.Service
}

func (d *dashboard) procedurePicks(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ CityID int }
	if !decodeDashboard(w, r, &input) {
		return
	}
	ctx := r.Context()
	city, err := d.db.City(ctx, input.CityID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	portalCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	watches, err := d.personal.WatchesByUser(ctx, user.ID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}

	var saved []domain.Procedure
	for _, watch := range watches {
		if watch.CityID == city.ID && watch.ServiceID > 0 {
			saved = append(saved, domain.Procedure{ID: watch.ServiceID})
		}
	}

	portalErr := d.ensureProcedureCatalog(portalCtx, user, city)
	var referred, recent, popular []domain.Procedure
	if !stopRecommendationRequests(portalErr) {
		err := d.runner.WithLuxMedClient(portalCtx, user, func(client luxmed.Client) error {
			var err, result error
			if referrals, ok := client.(interface {
				GetReferredProcedures(context.Context) ([]domain.Procedure, error)
			}); ok {
				referred, err = referrals.GetReferredProcedures(portalCtx)
				result = errors.Join(result, err)
				if stopRecommendationRequests(err) {
					return result
				}
			}
			recent, err = client.GetRecentProcedures(portalCtx)
			result = errors.Join(result, err)
			if stopRecommendationRequests(err) {
				return result
			}
			popular, err = client.GetPopularProcedures(portalCtx)
			return errors.Join(result, err)
		})
		portalErr = errors.Join(portalErr, err)
	}
	picks := procedurePicks{PortalIncomplete: portalErr != nil}
	seen := make(map[int]bool)
	groups := []struct {
		target     *[]domain.Service
		candidates []domain.Procedure
	}{
		{&picks.Referred, referred},
		{&picks.Recent, recent},
		{&picks.Saved, saved},
		{&picks.Popular, popular},
	}
	for _, group := range groups {
		isSaved := group.target == &picks.Saved
		if isSaved && len(picks.Recent) > 0 && !picks.PortalIncomplete {
			continue
		}
		const limit = 4
		for _, item := range group.candidates {
			if seen[item.ID] {
				continue
			}
			var service domain.Procedure
			var err error
			if isSaved {
				service, err = d.serviceForUser(ctx, user.ID, city.ID, item.ID)
			} else {
				service, err = d.db.Procedure(ctx, city.ID, item.ID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				dashboardResult(w, nil, err)
				return
			}
			seen[item.ID] = true
			*group.target = append(*group.target, domain.Service{ID: item.ID, Name: service.Name})
			if len(*group.target) == limit {
				break
			}
		}
	}
	reply(w, http.StatusOK, picks)
}

func stopRecommendationRequests(err error) bool {
	return errors.Is(err, luxmed.ErrAuthentication) || luxmed.RetryAfter(err) > 0 ||
		errors.Is(err, luxmed.ErrBrowserBusy) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled)
}

func (d *dashboard) ensureProcedureCatalog(ctx context.Context, user domain.User, city domain.City) error {
	cached, err := d.db.SearchProceduresPage(ctx, city.ID, "", 1, 0)
	if err != nil || len(cached) > 0 {
		return err
	}
	var items []domain.Service
	err = d.runner.WithLuxMedClient(ctx, user, func(client luxmed.Client) error {
		var err error
		items, err = client.GetServices(ctx)
		return err
	})
	if err != nil {
		return err
	}
	procedures := make([]domain.Procedure, 0, len(items))
	for _, item := range items {
		procedures = append(procedures, domain.Procedure{ID: item.ID, Name: item.Name})
	}
	return d.db.UpsertProcedures(ctx, city, procedures)
}

func (d *dashboard) serviceForUser(ctx context.Context, userID int64, cityID, serviceID int) (domain.Procedure, error) {
	service, err := d.db.Procedure(ctx, cityID, serviceID)
	if !errors.Is(err, sql.ErrNoRows) {
		return service, err
	}
	name, err := d.db.SavedWatchServiceName(ctx, userID, cityID, serviceID)
	return domain.Procedure{ID: serviceID, CityID: cityID, Name: name}, err
}

func (d *dashboard) providers(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input catalogInput
	if !decodeDashboard(w, r, &input) {
		return
	}
	service, err := d.serviceForUser(r.Context(), user.ID, input.CityID, input.ServiceID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	items, err := d.providersForUser(r.Context(), user, input.CityID, input.ServiceID)
	if err == nil && user.Ratings.UsesZnanyLekarz() {
		d.rememberProviders(user.ID, input.CityID, service, items.Doctors)
	}
	dashboardResult(w, items, err)
}

func (d *dashboard) settings(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct {
		Locale  string
		CityID  int
		Ratings domain.RatingChanges
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	if !slices.Contains(i18n.SupportedLocales, input.Locale) {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	var city domain.City
	var err error
	if input.CityID != 0 {
		city, err = d.db.City(r.Context(), input.CityID)
	}
	if err == nil {
		err = d.db.SavePreferences(r.Context(), user.ID, input.Locale, city, input.Ratings)
	}
	if err == nil {
		d.cfg.Ratings.SettingsChanged(user.ID, input.Ratings)
		if d.cfg.SyncAppMenu != nil && user.TelegramUserID != 0 {
			d.cfg.SyncAppMenu(r.Context(), user.ID)
		}
	}
	dashboardResult(w, nil, err)
}

func (d *dashboard) status(w http.ResponseWriter, r *http.Request, user domain.User) {
	d.setStatus(w, r, user, true)
}

func (d *dashboard) watchService() watches.Service {
	service := watches.Service{Store: d.db, MinimumInterval: d.cfg.MinimumInterval, Limited: d.restricted}
	if d.runner != nil {
		service.CheckAccount = d.runner.CheckWatchAccount
	}
	return service
}

func (d *dashboard) setStatus(w http.ResponseWriter, r *http.Request, user domain.User, allowDelete bool) {
	var input struct {
		ID            int64
		ConfigVersion int64
		Status        domain.WatchStatus
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	if input.Status != domain.WatchStatusActive && input.Status != domain.WatchStatusPaused &&
		!(allowDelete && input.Status == domain.WatchStatusDeleted) {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	dashboardResult(w, nil, d.watchService().SetStatus(r.Context(), user, input.ID, input.ConfigVersion, input.Status))
}

func (d *dashboard) providersForUser(ctx context.Context, user domain.User, cityID, serviceID int) (domain.DoctorsAndFacilities, error) {
	var providers domain.DoctorsAndFacilities
	err := d.runner.WithLuxMedClient(ctx, user, func(client luxmed.Client) error {
		var err error
		providers, err = client.GetDoctorsAndFacilities(ctx, cityID, serviceID)
		return err
	})
	return providers, err
}

func (d *dashboard) saveCredentials(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct {
		luxmed.Credentials
		CredentialRevision     *int64
		CredentialSaveRevision *int64
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	creds := input.Credentials
	creds.Login = strings.TrimSpace(creds.Login)
	if creds.Login == "" || len(creds.Login) > 254 || creds.Password == "" || len(creds.Password) > 1024 {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	id, ok := credentialAttemptID(r)
	if !ok {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	if input.CredentialRevision == nil || *input.CredentialRevision != user.CredentialRevision ||
		input.CredentialSaveRevision == nil || *input.CredentialSaveRevision != user.CredentialSaveRevision {
		dashboardResult(w, nil, access.ErrCredentialsChanged)
		return
	}
	dashboardResult(w, nil, d.saveLogin(r.Context(), user, creds, id))
}

func (d *dashboard) account(w http.ResponseWriter, r *http.Request, user domain.User) {
	check, err := d.checkAccount(r.Context(), user)
	result := struct {
		State              string `json:"state"`
		ReconnectRequired  bool
		ReconnectEpisodeID string `json:",omitempty"`
	}{
		State: "connected", ReconnectRequired: check.VerificationPending || check.EpisodeID != "",
		ReconnectEpisodeID: check.EpisodeID,
	}

	switch {
	case err == nil:
		if check.NoSavedSearches {
			result.State = string(store.LuxMedAccessNoSearches)
		} else if check.VerificationPending {
			result.State = "verification_pending"
		}
	case errors.Is(err, luxmed.ErrUnavailable):
		reply(w, http.StatusServiceUnavailable, nil)
		return
	case errors.Is(err, luxmed.ErrAuthentication):
		result.State = "needs_login"
	case errors.Is(err, luxmed.ErrBrowserBusy):
		reply(w, http.StatusTooManyRequests, nil)
		return
	default:
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	reply(w, http.StatusOK, result)
}

func credentialAttemptID(r *http.Request) (string, bool) {
	id := r.Header.Get("X-LuxMed-Login-Attempt")
	if len(id) > 64 {
		return "", false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return "", false
		}
	}
	return id, true
}

func dashboardCredentialRevisions(w http.ResponseWriter, r *http.Request) (domain.CredentialRevisions, bool) {
	var input struct {
		CredentialRevision     *int64
		CredentialSaveRevision *int64
	}
	if !decodeDashboard(w, r, &input) {
		return domain.CredentialRevisions{}, false
	}
	if input.CredentialRevision == nil || *input.CredentialRevision < 0 ||
		input.CredentialSaveRevision == nil || *input.CredentialSaveRevision < 0 {
		dashboardResult(w, nil, access.ErrCredentialsChanged)
		return domain.CredentialRevisions{}, false
	}
	return domain.CredentialRevisions{
		CredentialRevision: *input.CredentialRevision, CredentialSaveRevision: *input.CredentialSaveRevision,
	}, true
}

func (d *dashboard) forgetCredentials(w http.ResponseWriter, r *http.Request, user domain.User) {
	revisions, ok := dashboardCredentialRevisions(w, r)
	if !ok {
		return
	}
	token, ok := credentialAttemptID(r)
	if !ok {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	if token != "" {
		choice := d.personal.SelectBrowserLogin(user.ID, token, revisions, true)
		dashboardResult(w, nil, d.personal.ChooseBrowserLogin(r.Context(), user, choice))
		return
	}
	if revisions != user.CredentialRevisions() {
		dashboardResult(w, nil, access.ErrCredentialsChanged)
		return
	}
	dashboardResult(w, nil, d.personal.ForgetCredentials(r.Context(), user))
}

func (d *dashboard) browserLogin(w http.ResponseWriter, r *http.Request) {
	if d.usesWebSession(r) {
		d.authorizeWeb(d.selectBrowserLogin)(w, r)
		return
	}
	id, ok := d.sessions.verify(r.Header.Get("Authorization"), time.Now())
	if !ok || r.Header.Get("Origin") != d.cfg.Origin ||
		!authorizedUserWithMaxAge(r.Header.Get("X-Telegram-Init-Data"), d.cfg.BotID, id, time.Now(), dashboardSessionLifetime+5*time.Minute, d.key) {
		reply(w, http.StatusUnauthorized, nil)
		return
	}
	d.withUser(d.selectBrowserLogin, func(*http.Request) (int64, bool) { return id, true })(w, r)
}

func (d *dashboard) selectBrowserLogin(w http.ResponseWriter, r *http.Request, user domain.User) {
	token, ok := credentialAttemptID(r)
	if !ok {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	revisions, ok := dashboardCredentialRevisions(w, r)
	if !ok {
		return
	}
	attempt := d.personal.SelectBrowserLogin(user.ID, token, revisions, false)
	d.openBrowser(w, r, user, attempt)
}

func (d *dashboard) openBrowser(w http.ResponseWriter, r *http.Request, user domain.User, attempt *access.ChromeChoice) {
	if err := d.personal.ChooseBrowserLogin(r.Context(), user, attempt); err != nil {
		dashboardResult(w, nil, err)
		return
	}
	d.issueViewerLink(w, r, user)
}

// Reattach the transport without selecting a login mode or changing the credential revisions.
func (d *dashboard) resumeViewer(w http.ResponseWriter, r *http.Request, user domain.User) {
	if !d.recentTelegram(r, user) {
		reply(w, http.StatusUnauthorized, nil)
		return
	}
	_, saved, _, err := d.personal.BrowserLoginMode(r.Context(), user.ID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	if saved {
		dashboardResult(w, nil, access.ErrCredentialsChanged)
		return
	}
	d.issueViewerLink(w, r, user)
}

func (d *dashboard) issueViewerLink(w http.ResponseWriter, r *http.Request, user domain.User) {
	link, err := d.connect(r.Context(), d.profileKey(user))
	locale := i18n.Normalize(user.Locale, "pl")
	if err == nil && isWebRequest(r) {
		var body map[string]string
		body, err = webViewerLink(link, locale)
		dashboardResult(w, body, err)
		return
	}
	if err == nil {
		link += "&lang=" + locale
	}
	dashboardResult(w, map[string]string{"url": link}, err)
}

func decodeDashboard(w http.ResponseWriter, r *http.Request, target any) bool {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(target) != nil {
		reply(w, http.StatusBadRequest, nil)
		return false
	}
	return true
}

func dashboardResult(w http.ResponseWriter, value any, err error) {
	switch {
	case errors.Is(err, watches.ErrInvalid):
		reply(w, http.StatusBadRequest, nil)
	case errors.Is(err, watches.ErrForbidden):
		reply(w, http.StatusForbidden, nil)
	case errors.Is(err, watches.ErrVersionRequired):
		reply(w, http.StatusPreconditionRequired, nil)
	case errors.Is(err, access.ErrCredentialsChanged), errors.Is(err, watches.ErrStale):
		reply(w, http.StatusPreconditionFailed, nil)
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, watches.ErrNotFound):
		reply(w, http.StatusNotFound, nil)
	case errors.Is(err, luxmed.ErrUnavailable):
		reply(w, http.StatusServiceUnavailable, nil)
		return
	case errors.Is(err, luxmed.ErrAuthentication):
		reply(w, http.StatusConflict, map[string]string{"error": "needs_login"})
	case errors.Is(err, luxmed.ErrBrowserBusy):
		reply(w, http.StatusTooManyRequests, nil)
	case err != nil:
		reply(w, http.StatusServiceUnavailable, nil)
	default:
		if value == nil {
			reply(w, http.StatusNoContent, nil)
		} else {
			reply(w, http.StatusOK, value)
		}
	}
}

type watchInput struct {
	ID            int64
	CityID        int
	ServiceID     int
	DoctorID      int
	FacilityIDs   []int
	DateFrom      string
	DateTo        string
	NextDays      int
	TimeWindows   []domain.TimeWindow
	CheckMinutes  int
	ConfigVersion int64
	ReturnVersion bool
	AutoBook      *bool // Reject legacy consent embedded in filter forms.
}

func (d *dashboard) saveWatch(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input watchInput
	if !decodeDashboard(w, r, &input) {
		return
	}
	if input.AutoBook != nil {
		reply(w, http.StatusPreconditionRequired, nil)
		return
	}
	watch, ok := input.schedule(d.cfg.MinimumInterval, time.Now())
	if !ok {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	ctx := r.Context()
	var previous domain.Watch
	if input.ID != 0 {
		var err error
		previous, err = d.watchService().Get(ctx, user, input.ID)
		if err != nil {
			dashboardResult(w, nil, err)
			return
		}
		if input.ConfigVersion <= 0 {
			dashboardResult(w, nil, watches.ErrVersionRequired)
			return
		}
		if input.ConfigVersion != previous.ConfigVersion {
			dashboardResult(w, nil, watches.ErrStale)
			return
		}
	}
	city, err := d.db.City(ctx, input.CityID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	service, err := d.serviceForUser(ctx, user.ID, city.ID, input.ServiceID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	watch.ID, watch.UserID, watch.Name = input.ID, user.ID, service.Name+" · "+city.Name
	watch.ConfigVersion = input.ConfigVersion
	watch.CityID, watch.CityName = city.ID, city.Name
	watch.ServiceID, watch.ServiceName = service.ID, service.Name
	watch.DoctorMode, watch.FacilityMode = domain.DoctorModeAny, domain.FacilityModeAll
	if input.DoctorID != 0 || len(input.FacilityIDs) != 0 {
		if previous.CityID == city.ID && previous.ServiceID == service.ID &&
			(previous.DoctorID == nil && input.DoctorID == 0 || previous.DoctorID != nil && *previous.DoctorID == input.DoctorID) &&
			sameFacilitySelection(previous.FacilityIDs, input.FacilityIDs) {
			watch.DoctorID, watch.DoctorName, watch.DoctorMode = previous.DoctorID, previous.DoctorName, previous.DoctorMode
			watch.FacilityIDs, watch.FacilityNames, watch.FacilityMode = previous.FacilityIDs, previous.FacilityNames, previous.FacilityMode
		} else {
			data, err := d.providersForUser(ctx, user, city.ID, service.ID)
			if err != nil {
				dashboardResult(w, nil, err)
				return
			}
			if !input.applyProviders(&watch, data) {
				reply(w, http.StatusBadRequest, nil)
				return
			}
		}
	}
	if input.ID == 0 {
		watch.ID, err = d.watchService().Create(ctx, user, watch)
	} else {
		err = d.watchService().UpdateFilters(ctx, user, watch)
	}
	if input.ReturnVersion && err == nil {
		// Return the exact version just committed. Re-reading could report
		// another client's edit as the version approved in this form.
		dashboardResult(w, map[string]int64{"ID": watch.ID, "ConfigVersion": watch.ConfigVersion + 1}, nil)
		return
	}
	dashboardResult(w, nil, err)
}

func sameFacilitySelection(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		found := false
		for _, candidate := range b {
			found = found || candidate == id
		}
		if !found {
			return false
		}
	}
	return true
}

func (input watchInput) applyProviders(watch *domain.Watch, data domain.DoctorsAndFacilities) bool {
	if input.DoctorID != 0 {
		for _, doctor := range data.Doctors {
			if doctor.ID == input.DoctorID {
				watch.DoctorID, watch.DoctorName, watch.DoctorMode = &doctor.ID, doctor.DisplayName(), domain.DoctorModeExact
				break
			}
		}
		if watch.DoctorID == nil {
			return false
		}
	}
	for _, id := range input.FacilityIDs {
		for _, facility := range data.Facilities {
			if facility.ID == id {
				watch.FacilityIDs = append(watch.FacilityIDs, id)
				watch.FacilityNames = append(watch.FacilityNames, facility.Name)
				break
			}
		}
	}
	if len(watch.FacilityIDs) > 0 {
		watch.FacilityMode = domain.FacilityModeSelected
	}
	return len(watch.FacilityIDs) == len(input.FacilityIDs)
}

func (input watchInput) schedule(minimum time.Duration, now time.Time) (domain.Watch, bool) {
	var watch domain.Watch
	if input.ID < 0 || input.CheckMinutes < 1 || input.CheckMinutes > 1440 || input.DoctorID < 0 {
		return watch, false
	}
	watch.CheckIntervalSeconds = input.CheckMinutes * 60
	if input.DateFrom != "" || input.DateTo != "" {
		from, e1 := time.ParseInLocation(time.DateOnly, input.DateFrom, luxmed.Location())
		to, e2 := time.ParseInLocation(time.DateOnly, input.DateTo, luxmed.Location())
		if e1 != nil || e2 != nil {
			return watch, false
		}
		watch.DateFrom, watch.DateTo = &from, &to
	}
	watch.NextDays, watch.TimeWindows = input.NextDays, input.TimeWindows
	// Validate the submitted IDs before making any portal calls. Only the
	// resolved provider names and IDs are persisted below.
	filters := watch
	filters.CityID, filters.ServiceID, filters.FacilityIDs = input.CityID, input.ServiceID, input.FacilityIDs
	return watch, watches.ValidFilters(filters, minimum, now)
}
