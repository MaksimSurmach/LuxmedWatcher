package app

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"net/url"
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
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
)

const localProfile int64 = 1<<53 - 1

type Config struct {
	Origin                 string
	LocalLogin             bool
	BrowserOff             bool
	InterfaceModes         map[string]string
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
		MinimumInterval:      envDuration("MIN_CHECK_INTERVAL", 2*time.Minute),
		DefaultInterval:      envDuration("DEFAULT_CHECK_INTERVAL", 10*time.Minute),
		NotificationCooldown: envDuration("NOTIFICATION_COOLDOWN", 6*time.Hour),
		PollTimeout:          envInt("TELEGRAM_POLL_TIMEOUT", 30),
		LogLevel:             parseLogLevel(envString("LOG_LEVEL", "INFO")),
		HealthAddr:           envString("HEALTH_ADDR", "127.0.0.1:8080"),
		BrowserAPIURL:        strings.TrimSpace(os.Getenv("LUXMED_BROWSER_API_URL")),
		BrowserViewerURL:     envString("LUXMED_VIEWER_URL", "http://localhost:18769"),
		BrowserWorkerKey:     strings.TrimSpace(os.Getenv("LUXMED_WORKER_KEY")),
		MiniAppURL:           strings.TrimRight(strings.TrimSpace(os.Getenv("LUXMED_MINIAPP_URL")), "/"),
		MiniAppLink:          strings.TrimRight(strings.TrimSpace(os.Getenv("LUXMED_MINIAPP_LINK")), "/"),
		ControlKey:           strings.TrimSpace(os.Getenv("LUXMED_CONTROL_KEY")),
	}
	cfg.EnableRawLuxMedPayload = envBool("ENABLE_RAW_LUXMED_PAYLOAD", false)

	rawKey := os.Getenv("APP_MASTER_KEY")
	if path := os.Getenv("APP_MASTER_KEY_FILE"); path != "" {
		if rawKey != "" {
			return Config{}, fmt.Errorf("set only one of APP_MASTER_KEY and APP_MASTER_KEY_FILE")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read APP_MASTER_KEY_FILE: %w", err)
		}
		rawKey = string(data)
	}
	key, err := parseMasterKey(rawKey)
	if err != nil {
		return Config{}, err
	}
	cfg.MasterKey = key
	cfg.AdminTelegramIDs, err = browserconfig.ParseIDs("ADMIN_TELEGRAM_IDS", os.Getenv("ADMIN_TELEGRAM_IDS"))
	if err != nil {
		return Config{}, err
	}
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

	if err := cfg.configureInterfaces(); err != nil {
		return Config{}, err
	}
	if err := cfg.configureBrowser(); err != nil {
		return Config{}, err
	}
	// Widgets can open a Mini App only through its t.me direct link, which carries the slot as startapp.
	if link := cfg.MiniAppLink; link != "" && (cfg.MiniAppURL == "" || !strings.HasPrefix(link, "https://t.me/") || strings.ContainsAny(link, "?#")) {
		return Config{}, fmt.Errorf("LUXMED_MINIAPP_LINK must be a t.me Mini App link without a query, used with LUXMED_MINIAPP_URL")
	}
	if cfg.BrowserRoutes != nil {
		adminAssigned := cfg.LocalLogin || cfg.ProfileDir != ""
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
		if !adminAssigned {
			return Config{}, fmt.Errorf("browser routes require an assigned browser profile")
		}
	}
	// The private CLI always has its own identity, even with externally
	// hosted browser profiles. Never borrow an operator or Telegram profile.
	cfg.Bindings = append(cfg.Bindings, localBinding())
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
		cfg.BrowserOff = true
		cfg.LocalLogin = !webauth.EnabledFromEnv()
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
		if _, exists := routes[localProfile]; exists {
			return fmt.Errorf("reserved local browser profile")
		}
		cfg.BrowserRoutes = routes
		return nil
	}
	if mode == "external" {
		return fmt.Errorf("external browser mode requires worker endpoints")
	}
	cfg.ProfileDir, err = filepath.Abs(envString("LUXMED_PROFILE_DIR", "data/browser-profiles"))
	if err != nil {
		return err
	}
	cfg.BrowserRoutes = make(map[int64]viewer.Route)
	if strings.TrimSpace(os.Getenv("LUXMED_BROWSER_ACCOUNT_IDS")) != "" || strings.TrimSpace(os.Getenv("ADMIN_TELEGRAM_IDS")) != "" {
		cfg.BrowserRoutes, err = browserconfig.Local()
		if err != nil {
			return err
		}
	}
	if _, exists := cfg.BrowserRoutes[localProfile]; exists {
		return fmt.Errorf("reserved local browser profile")
	}
	cfg.LocalLogin = !webauth.EnabledFromEnv()
	cfg.BrowserRoutes[localProfile] = viewer.Route{}
	return nil
}

func localBinding() Binding {
	return Binding{Issuer: webauth.LocalIssuer, Subject: webauth.LocalSubject, Profile: localProfile}
}

func (cfg Config) webConfigured() bool {
	return cfg.InterfaceModes["web"] != "disabled" && (cfg.LocalLogin || webauth.EnabledFromEnv())
}

func (cfg *Config) configureInterfaces() error {
	for _, b := range cfg.Bindings {
		if b.Issuer == webauth.LocalIssuer || b.Profile == localProfile {
			return fmt.Errorf("reserved local owner in WATCHER_IDENTITIES")
		}
	}
	if cfg.AdminTelegramIDs[localProfile] {
		return fmt.Errorf("reserved local profile in ADMIN_TELEGRAM_IDS")
	}
	cfg.InterfaceModes = make(map[string]string)
	for name, env := range map[string]string{"web": "WATCHER_WEB", "mini": "WATCHER_MINIAPP", "telegram": "WATCHER_TELEGRAM"} {
		switch mode := envString(env, "on"); mode {
		case "on", "off", "disabled":
			cfg.InterfaceModes[name] = mode
		default:
			return fmt.Errorf("%s must be on, off or disabled", env)
		}
	}
	// A deployment lock cannot be lifted at runtime. Ignore settings
	// belonging to that adapter, including stale login configuration.
	if cfg.InterfaceModes["mini"] == "disabled" {
		cfg.MiniAppURL, cfg.MiniAppLink = "", ""
	}
	cfg.Origin = cfg.MiniAppURL
	if cfg.InterfaceModes["web"] != "disabled" {
		cfg.Origin = strings.TrimRight(envString("WATCHER_WEB_ORIGIN", cfg.MiniAppURL), "/")
	} else if cfg.MiniAppURL == "" {
		return nil
	}
	if cfg.MiniAppURL != "" && cfg.MiniAppURL != cfg.Origin {
		return fmt.Errorf("WATCHER_WEB_ORIGIN and LUXMED_MINIAPP_URL must use one origin")
	}
	if cfg.Origin == "" {
		_, port, err := net.SplitHostPort(cfg.HealthAddr)
		if err != nil {
			return fmt.Errorf("invalid HEALTH_ADDR: %w", err)
		}
		port = envString("LUXMED_HEALTH_PORT", port)
		cfg.Origin = "http://127.0.0.1:" + port
	}
	u, err := url.Parse(cfg.Origin)
	if err != nil || u.Hostname() == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Scheme != "https" && !viewer.LoopbackHTTP(u) {
		return fmt.Errorf("use an HTTPS origin or HTTP on loopback for Watcher")
	}
	if cfg.MiniAppURL != "" && u.Scheme != "https" {
		return fmt.Errorf("LUXMED_MINIAPP_URL requires HTTPS")
	}
	return nil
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
