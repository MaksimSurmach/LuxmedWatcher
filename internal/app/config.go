package app

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/app/browserconfig"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

type Config struct {
	Bindings               []Binding
	RecoverEpoch           int64
	TelegramToken          string
	DatabasePath           string
	DatabaseURL            string
	ReconnectJournalDir    string
	MasterKey              []byte
	DefaultLocale          string
	AdminTelegramIDs       map[int64]bool
	MinimumInterval        time.Duration
	DefaultInterval        time.Duration
	NotificationCooldown   time.Duration
	HistoryRetention       time.Duration
	PollTimeout            int
	LogLevel               slog.Level
	EnableRawLuxMedPayload bool
	HealthAddr             string
	BrowserAPIURL          string
	BrowserRoutes          map[int64]viewer.Route
	BrowserWorkerKey       string
	BrowserViewerURL       string
	MiniAppURL             string
	MiniAppLink            string
	ProfileDir             string
	ControlKey             string
	ControlTelegramID      int64
	ControlIssuer          string
	ControlSubject         string
}

func LoadConfig() (Config, error) {
	cfg := Config{
		TelegramToken:        strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")),
		DatabasePath:         envString("DATABASE_PATH", "data/luxmed-watcher.sqlite"),
		DatabaseURL:          strings.TrimSpace(os.Getenv("DATABASE_URL")),
		ReconnectJournalDir:  strings.TrimSpace(os.Getenv("RECONNECT_JOURNAL_DIR")),
		DefaultLocale:        envString("DEFAULT_LOCALE", "ru"),
		AdminTelegramIDs:     parseIDSet(os.Getenv("ADMIN_TELEGRAM_IDS")),
		MinimumInterval:      envDuration("MIN_CHECK_INTERVAL", 2*time.Minute),
		DefaultInterval:      envDuration("DEFAULT_CHECK_INTERVAL", 10*time.Minute),
		NotificationCooldown: envDuration("NOTIFICATION_COOLDOWN", 6*time.Hour),
		PollTimeout:          envInt("TELEGRAM_POLL_TIMEOUT", 30),
		LogLevel:             parseLogLevel(envString("LOG_LEVEL", "INFO")),
		HealthAddr:           envString("HEALTH_ADDR", ":8080"),
		BrowserAPIURL:        strings.TrimSpace(os.Getenv("LUXMED_BROWSER_API_URL")),
		BrowserViewerURL:     envString("LUXMED_VIEWER_URL", "http://localhost:18769"),
		BrowserWorkerKey:     strings.TrimSpace(os.Getenv("LUXMED_WORKER_KEY")),
		MiniAppURL:           strings.TrimRight(strings.TrimSpace(os.Getenv("LUXMED_MINIAPP_URL")), "/"),
		MiniAppLink:          strings.TrimRight(strings.TrimSpace(os.Getenv("LUXMED_MINIAPP_LINK")), "/"),
		ControlKey:           strings.TrimSpace(os.Getenv("LUXMED_CONTROL_KEY")),
	}
	cfg.EnableRawLuxMedPayload = envBool("ENABLE_RAW_LUXMED_PAYLOAD", false)

	key, err := parseMasterKey(os.Getenv("APP_MASTER_KEY"))
	if err != nil {
		return Config{}, err
	}
	cfg.MasterKey = key
	cfg.Bindings, err = parseBindings(os.Getenv("WATCHER_IDENTITIES"))
	if err != nil {
		return Config{}, err
	}
	if raw := os.Getenv("WATCHER_RECOVER_OWNER_EPOCH"); raw != "" {
		cfg.RecoverEpoch, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || cfg.RecoverEpoch <= 0 {
			return Config{}, fmt.Errorf("expected a positive WATCHER_RECOVER_OWNER_EPOCH")
		}
	}

	if err := cfg.configureBrowser(); err != nil {
		return Config{}, err
	}
	// Widgets can open a Mini App only through its t.me direct link, which carries the slot as startapp.
	if link := cfg.MiniAppLink; link != "" && (cfg.MiniAppURL == "" || !strings.HasPrefix(link, "https://t.me/") || strings.ContainsAny(link, "?#")) {
		return Config{}, fmt.Errorf("LUXMED_MINIAPP_LINK must be a t.me Mini App link without a query, used with LUXMED_MINIAPP_URL")
	}
	if cfg.BrowserRoutes != nil {
		adminAssigned := false
		for _, b := range cfg.Bindings {
			if b.Profile == 0 {
				continue
			}
			if _, ok := cfg.BrowserRoutes[b.Profile]; !ok || cfg.AdminTelegramIDs[b.Profile] && b.TelegramID == 0 {
				return Config{}, fmt.Errorf("profile requires a distinct browser route")
			}
			adminAssigned = true
		}
		for id := range cfg.AdminTelegramIDs {
			_, assigned := cfg.BrowserRoutes[id]
			adminAssigned = adminAssigned || assigned
		}
		if cfg.MiniAppURL == "" || !adminAssigned {
			return Config{}, fmt.Errorf("browser routes require the Mini App and an assigned browser profile")
		}
	}
	if err := cfg.configureControl(); err != nil {
		return Config{}, err
	}

	if !slices.Contains(i18n.SupportedLocales, cfg.DefaultLocale) {
		return Config{}, fmt.Errorf("DEFAULT_LOCALE must be one of %s", strings.Join(i18n.SupportedLocales, ", "))
	}
	if cfg.MinimumInterval < time.Second || cfg.PollTimeout < 1 || cfg.PollTimeout > 60 || cfg.NotificationCooldown < 0 {
		return Config{}, fmt.Errorf("invalid check interval, polling timeout or notification cooldown")
	}
	retentionDays := envInt("DATA_RETENTION_DAYS", 180)
	if retentionDays < 0 || retentionDays > 3650 {
		return Config{}, fmt.Errorf("DATA_RETENTION_DAYS must be between 0 and 3650")
	}
	cfg.HistoryRetention = time.Duration(retentionDays) * 24 * time.Hour
	if cfg.DefaultInterval < cfg.MinimumInterval {
		cfg.DefaultInterval = cfg.MinimumInterval
	}
	return cfg, nil
}

func (cfg *Config) configureBrowser() error {
	mode := envString("LUXMED_BROWSER_MODE", "")
	switch mode {
	case "off":
		cfg.BrowserAPIURL = ""
		if cfg.MiniAppURL != "" {
			return fmt.Errorf("dashboard sign-in requires browser support")
		}
		return nil
	case "", "builtin", "external":
	default:
		return fmt.Errorf("invalid LUXMED_BROWSER_MODE")
	}
	routes, err := browserconfig.FromEnv()
	if err != nil {
		return err
	}
	if os.Getenv("LUXMED_BROWSER_SHARED") == "1" && !security.ValidTicketKey(cfg.BrowserWorkerKey) {
		return fmt.Errorf("external shared workers require LUXMED_WORKER_KEY")
	}
	if routes != nil || cfg.BrowserAPIURL != "" {
		if mode == "builtin" {
			return fmt.Errorf("builtin mode cannot use external browser routes")
		}
		if routes == nil && len(cfg.AdminTelegramIDs) != 1 {
			return fmt.Errorf("browser mode requires exactly one admin Telegram ID")
		}
		cfg.BrowserRoutes = routes
		return nil
	}
	if cfg.MiniAppURL == "" {
		return nil
	}
	if mode == "external" {
		return fmt.Errorf("external browser mode requires worker endpoints")
	}
	cfg.ProfileDir, err = filepath.Abs(envString("LUXMED_PROFILE_DIR", "data/browser-profiles"))
	if err != nil {
		return err
	}
	cfg.BrowserRoutes, err = browserconfig.Local()
	return err
}

// A provider subject is opaque. Never normalize it, parse it as a Telegram ID,
// or fall back to the sole admin when either half of the pair was supplied.
func (cfg *Config) configureControl() error {
	issuer, subject := os.Getenv("WATCHER_CONTROL_ISSUER"), os.Getenv("WATCHER_CONTROL_SUBJECT")
	telegramID := strings.TrimSpace(os.Getenv("LUXMED_CONTROL_TELEGRAM_ID"))
	if cfg.ControlKey == "" && issuer == "" && subject == "" {
		return nil
	}
	if !security.ValidTicketKey(cfg.ControlKey) {
		return fmt.Errorf("LUXMED_CONTROL_KEY must be a 32-byte hex key")
	}
	if issuer != "" || subject != "" {
		if telegramID != "" || issuer == "" || subject == "" {
			return fmt.Errorf("set WATCHER_CONTROL_ISSUER and WATCHER_CONTROL_SUBJECT together without LUXMED_CONTROL_TELEGRAM_ID")
		}
		for _, b := range cfg.Bindings {
			if b.Issuer == issuer && b.Subject == subject && b.Profile > 0 {
				if _, ok := cfg.BrowserRoutes[b.Profile]; ok {
					cfg.ControlIssuer, cfg.ControlSubject = issuer, subject
					return nil
				}
			}
		}
		return fmt.Errorf("control identity must match WATCHER_IDENTITIES with an assigned browser profile")
	}
	if telegramID != "" {
		id, err := strconv.ParseInt(telegramID, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("invalid LUXMED_CONTROL_TELEGRAM_ID")
		}
		cfg.ControlTelegramID = id
		return nil
	}
	if len(cfg.AdminTelegramIDs) != 1 {
		return fmt.Errorf("set LUXMED_CONTROL_TELEGRAM_ID or both WATCHER_CONTROL_ISSUER and WATCHER_CONTROL_SUBJECT")
	}
	for id := range cfg.AdminTelegramIDs {
		cfg.ControlTelegramID = id
	}
	return nil
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envBool(key string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envDuration(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	if parsed, err := time.ParseDuration(value); err == nil {
		return parsed
	}
	seconds, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}

func parseIDSet(raw string) map[int64]bool {
	ids := make(map[int64]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err == nil {
			ids[id] = true
		}
	}
	return ids
}

func parseMasterKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("APP_MASTER_KEY is required; use 32 raw bytes encoded as base64")
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	if len(raw) == 32 {
		return []byte(raw), nil
	}
	return nil, fmt.Errorf("APP_MASTER_KEY must decode to 32 bytes")
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
