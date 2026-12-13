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
	"github.com/maksimsurmach/luxmed-watcher/adapters/postgres"
	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/adapters/webhook"
	"github.com/maksimsurmach/luxmed-watcher/internal/bot"
	"github.com/maksimsurmach/luxmed-watcher/internal/engine"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/miniapp"
	"github.com/maksimsurmach/luxmed-watcher/internal/observability"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type App struct {
	cfg    Config
	logger *slog.Logger
}

func New(cfg Config, logger *slog.Logger) *App {
	return &App{cfg: cfg, logger: logger}
}

func (a *App) Run(ctx context.Context) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var db *storage.DB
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
	defer db.Close()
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
			return errors.New("invalid TELEGRAM_BOT_TOKEN")
		}
		api = &tgbotapi.BotAPI{Token: a.cfg.TelegramToken, Self: tgbotapi.User{ID: id},
			Client: telegramHTTP{ctx: ctx, client: httpClient}}
		api.SetAPIEndpoint(tgbotapi.APIEndpoint)
	}

	var browsers map[int64]*luxmed.Browser
	routes := a.cfg.BrowserRoutes
	if routes == nil && a.cfg.BrowserAPIURL != "" {
		routes = make(map[int64]luxmed.BrowserRoute)
		for id := range a.cfg.AdminTelegramIDs {
			routes[id] = luxmed.BrowserRoute{API: a.cfg.BrowserAPIURL}
		}
	}
	if routes != nil {
		browsers = make(map[int64]*luxmed.Browser, len(routes))
		for id, route := range routes {
			browser, err := luxmed.NewRoutedBrowser(id, route, a.cfg.BrowserViewerURL, a.cfg.BrowserWorkerKey)
			if err != nil {
				return err
			}
			browsers[id] = browser
		}
	}
	var miniApp *viewer.Client
	if a.cfg.MiniAppURL != "" {
		miniApp, err = viewer.New(a.cfg.MiniAppAgentURL, a.cfg.MiniAppURL, a.cfg.MiniAppTicketKey)
		if err != nil {
			return err
		}
	}
	profiles := ratings.New(ctx, db)
	opts := engine.Options{
		Config: engine.Config{
			MinimumInterval: a.cfg.MinimumInterval, NotificationCooldown: a.cfg.NotificationCooldown,
			HistoryRetention: a.cfg.HistoryRetention, Logger: a.logger, RecoverEpoch: a.cfg.RecoverEpoch,
			Senders: map[delivery.Route]delivery.Sender{},
		},
		Browsers: browsers, RawPayloads: a.cfg.EnableRawLuxMedPayload,
		ObserveDoctors: profiles.ObserveAppointments,
	}
	if err = webhook.RegisterFromEnv(opts.Senders); err != nil {
		return err
	}
	var tgBot *bot.Bot
	if api != nil {
		tgBot = bot.New(api, db, catalog, bot.Config{
			Ratings:          profiles,
			DefaultLocale:    a.cfg.DefaultLocale,
			AdminTelegramIDs: a.cfg.AdminTelegramIDs,
			MinimumInterval:  a.cfg.MinimumInterval,
			DefaultInterval:  a.cfg.DefaultInterval,
			PollTimeout:      a.cfg.PollTimeout,
			Browsers:         browsers,
			MiniApp:          miniApp,
			MiniAppLink:      a.cfg.MiniAppLink,
			MenuClient:       telegramHTTP{ctx: ctx, client: &http.Client{Timeout: 3 * time.Second}},
		}, a.logger)
		opts.Notifier = tgBot
		opts.Senders[delivery.Route{Channel: "telegram", Instance: "default"}] = tgBot
	}
	host, err := engine.Open(ctx, db, cryptor, opts)
	if err != nil {
		return err
	}
	defer func() {
		if err := host.Close(); err != nil {
			a.logger.Error("release engine ownership", "err", err)
		}
	}()
	ctx = host.Context()
	if err = a.provision(ctx, db); err != nil {
		return err
	}
	runner := host.Runner
	if tgBot != nil {
		tgBot.SetRunner(runner)
	}
	dashboardCfg := miniapp.DashboardConfig{
		Ratings:         profiles,
		MinimumInterval: a.cfg.MinimumInterval,
		DefaultInterval: a.cfg.DefaultInterval,
	}
	if tgBot != nil {
		dashboardCfg.SyncAppMenu = tgBot.SyncAppMenu
		dashboardCfg.BotID = api.Self.ID
	}
	var dashboard http.Handler
	if miniApp != nil {
		dashboardCfg.Origin = miniApp.Origin()
		dashboardCfg.ProfileKey = func(u model.User) int64 { return u.ProfileKey }
		web, err := webauth.FromEnv(dashboardCfg.Origin)
		if err != nil {
			return err
		}
		if web != nil {
			dashboardCfg.WebAuth = web
			dashboardCfg.ResolveIdentity = a.resolveWeb(db)
		}
		dashboard = duringOwnership(host, miniapp.Dashboard(dashboardCfg, db, browsers, miniApp, runner))
	}
	var workers sync.WaitGroup
	if a.cfg.ControlKey != "" {
		if browsers[a.cfg.ControlTelegramID] == nil {
			return errors.New("control API user needs an assigned browser")
		}
		listener, err := net.Listen("tcp", "127.0.0.1:8094")
		if err != nil {
			return fmt.Errorf("listen for private control API: %w", err)
		}
		server := &http.Server{
			Handler:           duringOwnership(host, miniapp.Control(dashboardCfg, db, browsers, a.cfg.ControlTelegramID, a.cfg.ControlKey, runner)),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    8 << 10,
		}
		context.AfterFunc(ctx, func() { _ = server.Close() })
		workers.Go(func() {
			a.logger.Info("private control API listening", "addr", listener.Addr())
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.logger.Error("private control API stopped", "error", err)
				stop()
			}
		})
	}
	workers.Go(func() { observability.RunHealth(ctx, a.cfg.HealthAddr, db.Ping, dashboard, a.logger) })
	if tgBot != nil {
		workers.Go(func() {
			if err := tgBot.Run(ctx); err != nil {
				a.logger.Warn("Telegram polling stopped", "err", err)
			}
		})
	}
	a.logger.Info("watcher started", "telegram", tgBot != nil, "db", backend)
	err = host.Run()
	stop()
	workers.Wait()
	return err
}

func (a *App) configureReconnectJournal(db *storage.DB) error {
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
	ctx    context.Context
	client *http.Client
}

func (c telegramHTTP) Do(req *http.Request) (*http.Response, error) {
	// Bot API requests have no context unless the caller supplies one.
	if req.Context() == context.Background() {
		req = req.WithContext(c.ctx)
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
