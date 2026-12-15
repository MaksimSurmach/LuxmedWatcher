package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	provider "github.com/maksimsurmach/luxmed-watcher/adapters/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/adapters/postgres"
	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/adapters/webhook"
	"github.com/maksimsurmach/luxmed-watcher/adapters/znanylekarz"
	"github.com/maksimsurmach/luxmed-watcher/internal/bot"
	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/engine"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/miniapp"
	"github.com/maksimsurmach/luxmed-watcher/internal/observability"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

// applicationStore collects the capabilities used by the bundled executable.
// An embedded engine only needs store.EngineBackend.
type applicationStore interface {
	notificationStore
	interfaceStore
	store.EngineBackend
	bindingStore
	bot.Store
	miniapp.DashboardStore
	miniapp.ControlStore
	ratings.Store
	ActiveTelegramProfiles(context.Context) ([]int64, error)
	Ping(context.Context) error
	SetReconnectJournalDirectory(string) error
	Close() error
}

type App struct {
	cfg    Config
	logger *slog.Logger
}

func New(cfg Config, logger *slog.Logger) *App {
	return &App{cfg: cfg, logger: logger}
}

func (a *App) Run(ctx context.Context) (runErr error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var db applicationStore
	var err error
	backend := "sqlite"
	if a.cfg.DatabaseURL != "" {
		backend = "postgres"
		db, err = postgres.Open(ctx, a.cfg.DatabaseURL)
	} else {
		db, err = sqlite.Open(ctx, a.cfg.DatabasePath)
	}
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("close %s database: %w", backend, err))
		}
	}()
	if err := a.configureReconnectJournal(db); err != nil {
		return err
	}

	catalog, err := i18n.Load(a.cfg.DefaultLocale)
	if err != nil {
		return err
	}
	cryptor, err := security.NewCryptor(a.cfg.MasterKey)
	if err != nil {
		return err
	}
	if os.Getenv("LUXMED_MINIAPP_AGENT_URL") != "" || os.Getenv("LUXMED_INTERNAL_KEY") != "" {
		a.logger.Warn("remove obsolete LUXMED_MINIAPP_AGENT_URL and LUXMED_INTERNAL_KEY")
	}
	var api *tgbotapi.BotAPI
	if a.cfg.TelegramToken != "" {
		httpClient := &http.Client{
			Timeout: time.Duration(a.cfg.PollTimeout+10) * time.Second,
			// Keep delivery tracing scoped to a single Telegram request.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		// Connecting to Telegram must not block opening the engine. Bot.Run
		// verifies the bot identity and retries getMe before it polls.
		prefix, secret, ok := strings.Cut(a.cfg.TelegramToken, ":")
		id, parseErr := strconv.ParseInt(prefix, 10, 64)
		if !ok || secret == "" || parseErr != nil || id <= 0 {
			a.logger.Error("Telegram is unavailable: invalid TELEGRAM_BOT_TOKEN")
		} else {
			api = &tgbotapi.BotAPI{Token: a.cfg.TelegramToken, Self: tgbotapi.User{ID: id},
				Client: telegramHTTP{ctx: ctx, client: httpClient}}
			api.SetAPIEndpoint(tgbotapi.APIEndpoint)
		}
	}

	var browsers map[int64]*luxmed.Browser
	routes := a.cfg.BrowserRoutes
	if routes == nil && a.cfg.BrowserAPIURL != "" {
		routes = make(map[int64]luxmed.BrowserRoute)
		for id := range a.cfg.AdminTelegramIDs {
			routes[id] = luxmed.BrowserRoute{API: a.cfg.BrowserAPIURL, Viewer: os.Getenv("LUXMED_BROWSER_VIEWER_URL")}
		}
	}
	login := &loginViewer{dir: a.cfg.ProfileDir, guards: make(map[int64]*sync.Mutex)}
	if login.dir != "" {
		defer login.watchChildren()()
	}
	if routes != nil {
		browsers = make(map[int64]*luxmed.Browser, len(routes))
		for id, route := range routes {
			if login.dir != "" {
				guard := new(sync.Mutex)
				login.guards[id] = guard
				browsers[id] = luxmed.NewProfileBrowser(login.dir, id, guard)
				continue
			}
			browser, err := luxmed.NewRoutedBrowser(id, route, a.cfg.BrowserViewerURL, a.cfg.BrowserWorkerKey)
			if err != nil {
				return err
			}
			browsers[id] = browser
		}
	}
	if browsers != nil && api != nil {
		keys, err := db.ActiveTelegramProfiles(ctx)
		if err != nil {
			return fmt.Errorf("check Telegram profile assignments: %w", err)
		}
		missing := 0
		for _, key := range keys {
			if browsers[key] == nil {
				missing++
			}
		}
		if missing > 0 {
			a.logger.Warn("active Telegram accounts without browser access; check LUXMED_BROWSER_ACCOUNT_IDS or external routes", "count", missing)
		}
	}
	launches := viewer.Launchers(browsers)
	var status observability.Adapters
	for _, name := range []string{"telegram", "dashboard", "oidc", "control", "webhook"} {
		status.Set(name, "disabled")
	}
	runtimeCfg := a.cfg
	if api == nil {
		runtimeCfg.TelegramToken = ""
	}
	interfaces, err := newInterfaces(ctx, runtimeCfg, db, &status)
	if err != nil {
		return err
	}
	var miniApp *viewer.Client
	var wrap func(*miniapp.DashboardRoutes) http.Handler
	webEnabled := a.cfg.webConfigured()
	if webEnabled || a.cfg.MiniAppURL != "" && api != nil {
		cfg := miniapp.Config{Origin: a.cfg.Origin, Lifetime: interfaces.Lifetime, BrowserOff: a.cfg.BrowserOff, Workers: routes, WorkerKey: a.cfg.BrowserWorkerKey,
			ViewerOrigin: a.cfg.BrowserViewerURL, WebAuth: webEnabled}
		if api != nil {
			cfg.BotID = api.Self.ID
		}
		var view func(http.ResponseWriter, *http.Request, int64)
		if login.dir != "" {
			view = login.serve
		}
		miniApp, wrap, err = miniapp.NewEmbedded(cfg, os.DirFS("tools/miniapp/web"), os.DirFS("tools/browser-session/node_modules/@novnc/novnc"), view)
		if err != nil {
			return err
		}
	}
	profiles := ratings.New(ctx, db, &znanylekarz.Client{})
	opts := engine.Options{
		Config: engine.Config{Factory: provider.New,
			MinimumInterval: a.cfg.MinimumInterval, NotificationCooldown: a.cfg.NotificationCooldown,
			HistoryRetention: a.cfg.HistoryRetention, Logger: a.logger, RecoverEpoch: a.cfg.RecoverEpoch,
			Senders: map[delivery.Route]delivery.Sender{},
		},
		Browsers: portal.Profiles(browsers), RawPayloads: a.cfg.EnableRawLuxMedPayload,
		Ratings: profiles,
	}
	if err = webhook.RegisterFromEnv(opts.Senders); err != nil {
		profiles.Close()
		return err
	}
	notifications, err := registerNotifications(db, cryptor, opts.Senders)
	if err != nil {
		profiles.Close()
		return err
	}
	for route := range opts.Senders {
		status.Set(route.Channel, "ready")
	}
	var tgConfig bot.Config
	if api != nil {
		var telegramMini *viewer.Client
		if a.cfg.MiniAppURL != "" {
			telegramMini = miniApp
		}
		transport := api.Client.(telegramHTTP)
		transport.lifetime = func() context.Context { return interfaces.Lifetime("telegram") }
		api.Client = transport
		tgConfig = bot.Config{
			BuiltinBrowser: login.dir != "",
			AllowUnassigned: login.dir != "" && strings.TrimSpace(os.Getenv("LUXMED_BROWSER_ACCOUNT_IDS")) == "" &&
				(telegramMini == nil || len(launches) == 1 && launches[localProfile] != nil),
			Modes:            interfaces,
			Ratings:          profiles,
			DefaultLocale:    a.cfg.DefaultLocale,
			AdminTelegramIDs: a.cfg.AdminTelegramIDs,
			MinimumInterval:  a.cfg.MinimumInterval,
			DefaultInterval:  a.cfg.DefaultInterval,
			PollTimeout:      a.cfg.PollTimeout,
			Browsers:         launches,
			MiniApp:          telegramMini,
			MiniAppLink:      a.cfg.MiniAppLink,
			MenuClient:       telegramHTTP{ctx: ctx, client: &http.Client{Timeout: 3 * time.Second}},
		}
		sender := bot.NewSender(api, db, catalog, tgConfig, a.logger)
		opts.Notifier = sender
		opts.Senders[delivery.Route{Channel: "telegram", Instance: "default"}] = sender
	}
	host, err := engine.Open(ctx, db, cryptor, opts)
	if err != nil {
		profiles.Close()
		return err
	}
	defer func() {
		if err := host.Close(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("release engine ownership: %w", err))
		}
	}()
	ctx = host.Context()
	var viewerIssuer core.ViewerIssuer
	if miniApp != nil {
		viewerIssuer = miniApp.Ticket
	}
	facade := core.Attach(host, opts.Browsers, viewerIssuer)
	if err = a.provision(ctx, db); err != nil {
		return err
	}
	if err := reconcileNotifications(ctx, db, a.cfg.Bindings, opts.Senders); err != nil {
		return fmt.Errorf("reconcile configured notification targets: %w", err)
	}
	runner := host.Runner
	var tgBot *bot.Bot
	if api != nil {
		tgConfig.IsPrimary = db.IsPrimaryIdentity

		tgConfig.Engine = facade
		tgConfig.Commands = runner
		tgConfig.ReportState = func(state string) {
			if state != "stopped" && interfaces.Lifetime("telegram") != nil {
				status.Set("telegram", state)
			}
		}
		tgBot = bot.New(api, db, catalog, tgConfig, a.logger)
	}
	dashboardCfg := miniapp.DashboardConfig{
		Notifications: notifications,
		Logger:        a.logger, BrowserOff: a.cfg.BrowserOff,
		Engine: facade, IsPrimary: db.IsPrimaryIdentity, AdminTelegramIDs: a.cfg.AdminTelegramIDs,
		Ratings:         profiles,
		MinimumInterval: a.cfg.MinimumInterval,
		DefaultInterval: a.cfg.DefaultInterval,
	}
	if tgBot != nil {
		dashboardCfg.SyncAppMenu = tgBot.SyncAppMenu
		dashboardCfg.BotID = api.Self.ID
		dashboardCfg.TelegramEnabled = func() bool { return interfaces.Lifetime("telegram") != nil }
	}
	var dashboard http.Handler
	if miniApp != nil {
		dashboardCfg.Origin = miniApp.Origin()
		dashboardCfg.ProfileKey = func(u model.User) int64 { return u.ProfileKey }
		if interfaces.local != nil {
			dashboardCfg.WebAuth = interfaces.local
			interfaces.states["web"].revoke = interfaces.local.RevokeAll
		} else if webEnabled {
			web, err := webauth.FromEnv(dashboardCfg.Origin)
			if err != nil {
				return err
			}
			status.Set("oidc", "ready")
			dashboardCfg.WebAuth = web
			interfaces.states["web"].revoke = web.RevokeAll
		}
		dashboardCfg.ResolveIdentity = a.resolveWeb(db)
		handlers := miniapp.Dashboard(dashboardCfg, db, launches, miniApp, runner)
		interfaces.states["mini"].revoke = handlers.RevokeMini
		dashboard = duringOwnership(host, wrap(handlers))
	}
	listener, err := net.Listen("tcp", a.cfg.HealthAddr)
	if err != nil {
		return fmt.Errorf("listen for Watcher HTTP: %w", err)
	}
	defer listener.Close()
	var workers sync.WaitGroup
	if a.cfg.ControlKey != "" {
		if a.cfg.ControlIssuer != "" {
			resolve := a.resolveWeb(db)
			dashboardCfg.ControlUser = func(ctx context.Context) (model.User, error) {
				return resolve(ctx, a.cfg.ControlIssuer, a.cfg.ControlSubject)
			}
			owner, err := dashboardCfg.ControlUser(ctx)
			if err != nil || browsers[owner.ProfileKey] == nil {
				return errors.New("control API identity requires an active assigned profile")
			}
		} else if browsers[a.cfg.ControlTelegramID] == nil {
			return errors.New("control API user needs an assigned browser")
		}
		listener, err := security.ListenControl()
		if err != nil {
			return fmt.Errorf("listen for private control API: %w", err)
		}
		server := &http.Server{
			Handler:           duringOwnership(host, miniapp.Control(dashboardCfg, db, launches, a.cfg.ControlTelegramID, a.cfg.ControlKey, runner)),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    8 << 10,
		}
		context.AfterFunc(ctx, func() { _ = server.Close() })
		workers.Go(func() {
			status.Set("control", "running")
			a.logger.Info("private control API listening", "addr", listener.Addr())
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				status.Set("control", "failed")
				a.logger.Error("private control API stopped", "error", err)
				stop()
			}
		})
	}
	cli := cliServer{facade: facade, modes: interfaces, notifications: notifications, resolve: a.resolveWeb(db)}
	if err := cli.serve(ctx, &workers); err != nil {
		stop()
		workers.Wait()
		return err
	}
	var serveErr error
	workers.Go(func() {
		serveErr = observability.Serve(ctx, listener, db.Ping, dashboard, &status)
		if serveErr != nil {
			stop()
		}
	})
	if tgBot != nil {
		workers.Go(func() {
			for ctx.Err() == nil {
				life, changed := interfaces.Watch("telegram")
				if life != nil {
					// Preserve the poll offset and any pending private credential prompt.
					if err := tgBot.Run(life); err != nil {
						tgConfig.ReportState("failed")
						a.logger.Warn("Telegram polling stopped", "err", err)
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-changed:
				}
			}
		})
	}
	a.logger.Info("watcher started", "interfaces", interfaces.Status(), "db", backend)
	err = host.Run()
	stop()
	workers.Wait()
	return errors.Join(err, serveErr)
}

func (a *App) configureReconnectJournal(db interface{ SetReconnectJournalDirectory(string) error }) error {
	if a.cfg.ReconnectJournalDir == "-" && a.cfg.DatabaseURL != "" {
		return nil
	}
	if a.cfg.ReconnectJournalDir != "" {
		return db.SetReconnectJournalDirectory(a.cfg.ReconnectJournalDir)
	}
	if a.cfg.DatabasePath != "" || a.cfg.DatabaseURL == "" {
		err := db.SetReconnectJournalDirectory(a.cfg.DatabasePath + ".reconnect")
		if err == nil || a.cfg.DatabaseURL == "" {
			return err
		}
	}
	dir, err := postgresReconnectJournal(a.cfg.DatabaseURL)
	if err == nil {
		err = db.SetReconnectJournalDirectory(dir)
	}
	if err != nil {
		a.logger.Warn("reconnect journal unavailable, using PostgreSQL for rejection records", "err", err)
	}
	return nil
}

func postgresReconnectJournal(databaseURL string) (string, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(home, ".local", "state")
	}
	database, err := url.Parse(databaseURL)
	if err != nil {
		return "", errors.New("invalid database URL for reconnect journal")
	}
	// Keep the same path across credential rotation.
	options := database.Query()
	identity := database.Host + database.Path + "?" + options.Get("host") + ":" +
		options.Get("port") + ":" + options.Get("search_path")
	key := sha256.Sum256([]byte(identity))
	return filepath.Join(state, "luxmed-watcher", fmt.Sprintf("reconnect-%x", key[:16])), nil
}

type telegramHTTP struct {
	ctx      context.Context
	client   *http.Client
	lifetime func() context.Context
}

func (c telegramHTTP) Do(req *http.Request) (*http.Response, error) {
	// Bot API requests have no context unless the caller supplies one.
	life := c.ctx
	if c.lifetime != nil {
		life = c.lifetime()
		if life == nil {
			return nil, bot.ErrTelegramDisabled
		}
	}
	if req.Context() == context.Background() {
		req = req.WithContext(life)
	}
	return c.client.Do(req)
}

// Shutdown stops accepting requests before releasing the database epoch.
// Keep admitted requests counted until the handler has actually returned.
func duringOwnership(h *engine.Host, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, done, err := h.Begin(r.Context())
		if err != nil {
			http.Error(w, "watcher stopping", http.StatusServiceUnavailable)
			return
		}
		defer done()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
