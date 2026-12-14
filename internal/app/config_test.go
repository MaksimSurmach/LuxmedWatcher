package app

import (
	"strings"
	"testing"
)

func TestControlIdentitySelection(t *testing.T) {
	key := strings.Repeat("3a", 32)
	t.Setenv("APP_MASTER_KEY", strings.Repeat("x", 32))
	t.Setenv("LUXMED_BROWSER_SHARED", "")
	t.Setenv("LUXMED_BROWSER_ROUTES", `{"81":{"api":"http://worker:9200","viewer":"http://worker:9201/vnc"}}`)
	t.Setenv("LUXMED_MINIAPP_URL", "https://watcher.test")
	t.Setenv("LUXMED_MINIAPP_LINK", "")
	t.Setenv("ADMIN_TELEGRAM_IDS", "77")
	t.Setenv("WATCHER_IDENTITIES", `[{"issuer":"oidc","subject":"77","profile":81},{"issuer":"oidc","subject":"unassigned"}]`)
	for _, tc := range []struct {
		name, issuer, subject, telegram, key string
		wantID                               int64
		reject                               bool
	}{
		{"explicit web", "oidc", "77", "", key, 0, false},
		{"legacy sole admin", "", "", "", key, 77, false},
		{"explicit Telegram", "", "", "55", key, 55, false},
		{"invalid Telegram", "", "", "-1", key, 0, true},
		{"missing key", "oidc", "77", "", "", 0, true},
		{"both assignments", "oidc", "77", "77", key, 0, true},
		{"unknown issuer", "other", "77", "", key, 0, true},
		{"subject whitespace significant", "oidc", " 77", "", key, 0, true},
		{"unassigned", "oidc", "unassigned", "", key, 0, true},
		{"issuer only", "oidc", "", "", key, 0, true},
		{"subject only", "", "77", "", key, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WATCHER_CONTROL_ISSUER", tc.issuer)
			t.Setenv("WATCHER_CONTROL_SUBJECT", tc.subject)
			t.Setenv("LUXMED_CONTROL_TELEGRAM_ID", tc.telegram)
			t.Setenv("LUXMED_CONTROL_KEY", tc.key)
			cfg, err := LoadConfig()
			if (err != nil) != tc.reject {
				t.Fatalf("rejected = %v, want %v: %v", err != nil, tc.reject, err)
			}
			if !tc.reject && (cfg.ControlIssuer != tc.issuer || cfg.ControlSubject != tc.subject || cfg.ControlTelegramID != tc.wantID) {
				t.Fatal("wrong control assignment")
			}
		})
	}
}

func TestBrowserIDsMatchBotConfiguration(t *testing.T) {
	for _, name := range []string{"LUXMED_BROWSER_MODE", "LUXMED_MINIAPP_LINK", "LUXMED_BROWSER_ACCOUNT_IDS", "LUXMED_BROWSER_ROUTES", "LUXMED_BROWSER_API_URL", "LUXMED_BROWSER_SHARED", "LUXMED_CONTROL_KEY", "WATCHER_IDENTITIES"} {
		t.Setenv(name, "")
	}
	t.Setenv("APP_MASTER_KEY", strings.Repeat("x", 32))
	for _, url := range []string{"", "https://app.test"} {
		t.Setenv("LUXMED_MINIAPP_URL", url)
		for _, ids := range []string{"42,", "42,,77", " 42 , 77 "} {
			t.Setenv("ADMIN_TELEGRAM_IDS", ids)
			c, err := LoadConfig()
			if err != nil || !c.AdminTelegramIDs[42] || url != "" && len(c.BrowserRoutes) != len(c.AdminTelegramIDs) {
				t.Fatalf("ids=%s url=%s err=%v", ids, url, err)
			}
		}
		t.Setenv("ADMIN_TELEGRAM_IDS", "42,x")
		if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "ADMIN_TELEGRAM_IDS") {
			t.Fatal("missing invalid ID error")
		}
	}
	t.Setenv("ADMIN_TELEGRAM_IDS", "42")
	t.Setenv("LUXMED_MINIAPP_URL", "")
	t.Setenv("LUXMED_BROWSER_MODE", "builtin")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "LUXMED_MINIAPP_URL") {
		t.Fatal("missing interactive origin error")
	}
}
