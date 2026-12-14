package miniapp

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

const dashboardPrefix = "/api/dashboard/"

type Commands interface {
	ManualCheck(context.Context, domain.Watch) (int, error)
	BookSlot(context.Context, domain.User, int64) (domain.Booking, bool, error)
	CheckWatchAccount(context.Context, domain.User) error
	CheckBrowserSession(context.Context, domain.User) (access.BrowserSessionCheck, error)
	SaveCredentialsForAttempt(context.Context, domain.User, portal.Credentials, string) error
	WithLuxMedClient(context.Context, domain.User, func(portal.Client) error) error
}
type DashboardConfig struct {
	Notifications    Notifications
	BrowserOff       bool
	Logger           *slog.Logger
	ControlUser      func(context.Context) (domain.User, error)
	Engine           *watcher.Engine
	IsPrimary        func(context.Context, int64, string, string) (bool, error)
	AdminTelegramIDs map[int64]bool
	Ratings          *ratings.Service
	Origin           string
	BotID            int64
	MinimumInterval  time.Duration
	DefaultInterval  time.Duration
	SyncAppMenu      func(context.Context, int64)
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
	db           ControlStore
	personal     dashboardActions
	browsers     viewer.Profiles
	connect      func(context.Context, int64) (string, error)
	runner       Commands
	checkAccount func(context.Context, domain.User) (access.BrowserSessionCheck, error)
	saveLogin    func(context.Context, domain.User, portal.Credentials, string) error
}

func Dashboard(
	cfg DashboardConfig,
	db DashboardStore,
	browsers viewer.Profiles,
	app *viewer.Client,
	runner Commands,
) *DashboardRoutes {
	normalizeWebAuth(&cfg)
	d := &dashboard{
		cfg: cfg, key: productionKey(), sessions: newSessions(), db: db, personal: db, browsers: browsers,
		connect: app.Ticket, runner: runner, saveLogin: runner.SaveCredentialsForAttempt, checkAccount: runner.CheckBrowserSession,
	}
	return d.handler()
}

type DashboardRoutes struct {
	RevokeMini func()
	http.Handler
	viewerProfile func(*http.Request) (viewerGrant, int)
}

func (d *dashboard) handler() *DashboardRoutes {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+dashboardPrefix+"auth", d.authorizeTelegram(func(w http.ResponseWriter, r *http.Request, user domain.User) {
		token := d.sessions.issue(user.TelegramUserID, time.Now())
		// If a switch raced with authentication, never return a token from the next activation.
		if lifetime, ok := r.Context().Value(lifetimeKey{}).(context.Context); ok && lifetime.Err() != nil {
			http.NotFound(w, r)
			return
		}
		reply(w, http.StatusOK, map[string]string{"token": token})
	}))
	mux.HandleFunc("POST "+dashboardPrefix+"load", d.authorize(d.load))
	mux.HandleFunc("POST "+dashboardPrefix+"history", d.authorize(d.history))
	mux.HandleFunc("POST "+dashboardPrefix+"schedule", d.authorize(d.schedule))
	mux.HandleFunc("POST "+dashboardPrefix+"place", d.authorize(d.place))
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
		mux.HandleFunc("POST "+dashboardPrefix+"booking-status", d.authorize(d.bookingStatus))
		mux.HandleFunc("POST "+dashboardPrefix+"book", dashboardDeadline(d.authorize(d.book)))
		mux.HandleFunc("POST "+dashboardPrefix+"autobook", d.authorize(d.autoBook))
		mux.HandleFunc("POST "+dashboardPrefix+"reminders", d.authorize(d.reminders))
	}
	mux.HandleFunc("POST "+dashboardPrefix+"credentials", dashboardDeadline(d.authorize(d.saveCredentials)))
	mux.HandleFunc("POST "+dashboardPrefix+"forget-credentials", d.authorize(d.forgetCredentials))
	mux.HandleFunc("POST "+dashboardPrefix+"account", dashboardDeadline(d.authorize(d.account)))
	if !d.cfg.BrowserOff {
		mux.HandleFunc("POST "+dashboardPrefix+"connect", d.authorize(d.selectBrowserLogin))
		mux.HandleFunc("POST "+dashboardPrefix+"resume-viewer", d.authorize(d.resumeViewer))
	}
	d.webRoutes(mux)
	return &DashboardRoutes{Handler: mux, viewerProfile: d.viewerProfile, RevokeMini: d.sessions.revokeAll}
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
	bearer := d.withUser(action, false)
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
	return d.withUser(action, true)
}

func (d *dashboard) withUser(action dashboardAction, launch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, status := d.telegramUser(r, launch)
		if status != http.StatusOK {
			reply(w, status, nil)
			return
		}
		action(w, r, user)
	}
}

func (d *dashboard) telegramUser(r *http.Request, launch bool) (domain.User, int) {
	if r.Header.Get("Origin") != d.cfg.Origin {
		return domain.User{}, http.StatusUnauthorized
	}
	var id int64
	var ok bool
	if launch {
		id, ok = verifiedTelegramID(r.Header.Get("X-Telegram-Init-Data"), d.cfg.BotID, time.Now(), 5*time.Minute, d.key)
	} else {
		id, ok = d.sessions.verify(r.Header.Get("Authorization"), time.Now())
	}
	if !ok {
		return domain.User{}, http.StatusUnauthorized
	}
	user, err := d.db.UserByTelegramID(r.Context(), id)
	return user, d.assignedStatus(user, err)
}

func (d *dashboard) assignedStatus(user domain.User, err error) int {
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!user.IsActive() || (d.restricted || !d.cfg.BrowserOff) && d.browsers[d.profileKey(user)] == nil) {
		return http.StatusForbidden
	}
	if err != nil {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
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

type historyDay = core.HistoryDay

type dashboardHistoryCursor struct {
	View   string
	Offset int
}

type workspace struct {
	BrowserOff     bool `json:",omitempty"`
	Watches        []domain.Watch
	Locale         string
	CityID         *int
	CityName       string
	MinimumMinutes int
	DefaultMinutes int
}

func (d *dashboard) workspace(user domain.User, watches []domain.Watch) workspace {
	return workspace{d.cfg.BrowserOff, watches, user.Locale, user.PreferredCityID, user.PreferredCityName,
		int((d.cfg.MinimumInterval + time.Minute - 1) / time.Minute),
		int((d.cfg.DefaultInterval + time.Minute - 1) / time.Minute)}
}

func (d *dashboard) load(w http.ResponseWriter, r *http.Request, user domain.User) {
	watches, access, err := d.personal.WatchesWithReconnectState(r.Context(), user.ID)
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	available, err := d.personal.AvailableHistoryCount(r.Context(), user.ID, time.Now())
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	bookings, err := d.personal.UserBookings(r.Context(), user.ID, time.Now())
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
		workspace
		AvailableSlots     int
		ReconnectRequired  bool
		ReconnectEpisodeID string `json:",omitempty"`
		ConfirmedUnix      *int64
		AccountStatus      store.LuxMedAccessStatus
	}{user.Ratings, d.runner != nil, bookings, access.SavedLogin, access.HasCredentials, access.CredentialRevision, access.CredentialSaveRevision,
		d.workspace(user, watches), available, access.EpisodeID != "", access.EpisodeID, access.ConfirmedUnix, access.Status})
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
		ids, days, selected = core.GroupHistory(index, selected)
	}
	history := core.History{Source: d.personal, UserID: user.ID, AsOf: now}
	visible, offset, err := history.VisiblePage(r.Context(), ids, pageSize, offset)
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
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
		item, err := d.personal.ScheduleSlot(r.Context(), user.ID, input.SlotID, now)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		if err == nil && item.DateTime.In(model.Location()).Format(time.DateOnly) == selected {
			visible = append(visible, item)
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
		visits, err := d.personal.UserBookings(r.Context(), user.ID, now)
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

func (d *dashboard) directory(user domain.User) core.Catalog {
	return core.Catalog{Store: d.db, User: user, Portal: d.runner, Ratings: d.cfg.Ratings}
}

func (d *dashboard) cities(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ Refresh bool }
	if r.Method != http.MethodGet && !decodeDashboard(w, r, &input) {
		return
	}
	items, err := d.directory(user).Cities(r.Context(), input.Refresh, 0)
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
	page, err := d.directory(user).SearchProcedures(r.Context(), input.CityID, input.Query, 24, input.Offset)
	dashboardResult(w, page, err)
}

type procedurePicks = core.ProcedurePicks

func (d *dashboard) procedurePicks(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ CityID int }
	if !decodeDashboard(w, r, &input) {
		return
	}
	picks, err := d.directory(user).ProcedurePicks(r.Context(), d.db, input.CityID)
	dashboardResult(w, picks, err)
}

func (d *dashboard) providers(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input catalogInput
	if !decodeDashboard(w, r, &input) {
		return
	}
	_, err := d.directory(user).Service(r.Context(), input.CityID, input.ServiceID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	items, err := d.directory(user).Providers(r.Context(), input.CityID, input.ServiceID)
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
	if d.restricted && input.Ratings != (domain.RatingChanges{}) {
		reply(w, http.StatusForbidden, nil)
		return
	}
	err := core.SavePreferences(r.Context(), d.db, d.cfg.Ratings, user, input.Locale, input.CityID, input.Ratings)
	if err == nil {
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

func (d *dashboard) saveCredentials(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct {
		portal.Credentials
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
	case errors.Is(err, portal.ErrUnavailable):
		reply(w, http.StatusServiceUnavailable, nil)
		return
	case errors.Is(err, portal.ErrAuthentication):
		result.State = "needs_login"
	case errors.Is(err, portal.ErrBrowserBusy):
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

func (d *dashboard) selectBrowserLogin(w http.ResponseWriter, r *http.Request, user domain.User) {
	if !d.recentTelegram(r, user) {
		reply(w, http.StatusUnauthorized, nil)
		return
	}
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
	ticket, err := d.connect(r.Context(), d.profileKey(user))
	dashboardResult(w, map[string]string{"ticket": ticket}, err)
}

func decodeDashboard(w http.ResponseWriter, r *http.Request, target any) bool {
	return decodeRequest(w, r, target, 32<<10)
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
	case errors.Is(err, portal.ErrUnavailable):
		reply(w, http.StatusServiceUnavailable, nil)
		return
	case errors.Is(err, portal.ErrAuthentication):
		reply(w, http.StatusConflict, map[string]string{"error": "needs_login"})
	case errors.Is(err, portal.ErrBrowserBusy):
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
	DoctorRules   *model.DoctorRules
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
	service, err := d.directory(user).Service(ctx, city.ID, input.ServiceID)
	if err != nil {
		dashboardResult(w, nil, err)
		return
	}
	watch.ID, watch.UserID, watch.Name = input.ID, user.ID, service.Name+" · "+city.Name
	watch.ConfigVersion = input.ConfigVersion
	watch.CityID, watch.CityName = city.ID, city.Name
	watch.ServiceID, watch.ServiceName = service.ID, service.Name
	watch.DoctorMode, watch.FacilityMode = domain.DoctorModeAny, domain.FacilityModeAll
	// Do not let an old client silently discard the doctor's restrictions.
	if input.DoctorRules == nil && previous.DoctorRules.Active() {
		reply(w, http.StatusPreconditionRequired, nil)
		return
	}
	if input.DoctorID != 0 || watch.DoctorRules.Active() || len(input.FacilityIDs) != 0 {
		if previous.CityID == city.ID && previous.ServiceID == service.ID &&
			(previous.DoctorID == nil && input.DoctorID == 0 || previous.DoctorID != nil && *previous.DoctorID == input.DoctorID) &&
			previous.DoctorRules.Equal(watch.DoctorRules) && sameFacilitySelection(previous.FacilityIDs, input.FacilityIDs) {
			watch.DoctorID, watch.DoctorName, watch.DoctorMode = previous.DoctorID, previous.DoctorName, previous.DoctorMode
			watch.FacilityIDs, watch.FacilityNames, watch.FacilityMode = previous.FacilityIDs, previous.FacilityNames, previous.FacilityMode
		} else {
			data, err := d.directory(user).Providers(ctx, city.ID, service.ID)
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
	if watch.DoctorRules.Active() {
		known := make(map[int]bool, len(data.Doctors))
		for _, doctor := range data.Doctors {
			known[doctor.ID] = true
		}
		for _, ids := range [][]int{watch.DoctorRules.Favorites, watch.DoctorRules.Excluded} {
			for _, id := range ids {
				if !known[id] {
					return false
				}
			}
		}
	}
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
	if input.DoctorRules != nil {
		watch.DoctorRules = *input.DoctorRules
		if input.DoctorID != 0 && watch.DoctorRules.Active() {
			return watch, false
		}
	}
	watch.CheckIntervalSeconds = input.CheckMinutes * 60
	if input.DateFrom != "" || input.DateTo != "" {
		from, e1 := time.ParseInLocation(time.DateOnly, input.DateFrom, model.Location())
		to, e2 := time.ParseInLocation(time.DateOnly, input.DateTo, model.Location())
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
