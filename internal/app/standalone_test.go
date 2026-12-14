//go:build unix && !aix && !solaris

package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise first login, the same running engine's private socket, and restart
// against disposable SQLite. Never use an inherited account or portal.
func TestStandaloneWebAndCLI(t *testing.T) {
	t.Chdir("../..")
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		for _, prefix := range []string{"WATCHER_", "LUXMED_", "APP_MASTER_KEY", "DATABASE_", "TELEGRAM_", "ADMIN_TELEGRAM_IDS"} {
			if strings.HasPrefix(name, prefix) {
				t.Setenv(name, "")
			}
		}
	}
	// Keep the socket name below the Unix path limit, including on macOS.
	dir, err := os.MkdirTemp("/tmp", "watcher-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("HOME", dir)
	for _, name := range []string{"WATCHER_RECIPIENTS", "WATCHER_PUSH_CONTACT", "WATCHER_PUSH_KEY_FILE", "WATCHER_TELEGRAM"} {
		t.Setenv(name, "")
	}
	t.Setenv("WATCHER_RECIPIENTS", `[{"issuer":"watcher:local","subject":"owner","channel":"slack","url":"https://slack.invalid/test"}]`)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("DATABASE_PATH", filepath.Join(dir, "watcher.sqlite"))
	t.Setenv("LUXMED_PROFILE_DIR", filepath.Join(dir, "profiles"))
	t.Setenv("RECONNECT_JOURNAL_DIR", filepath.Join(dir, "journal"))
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("x", 32)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_MASTER_KEY_FILE", key)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HEALTH_ADDR", listener.Addr().String())
	listener.Close()
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := cfg.Origin
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Timeout: 2 * time.Second, Jar: jar}
	run := func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))).Run(ctx) }()
		closeServer := func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("server did not stop")
			}
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			res, err := client.Get(endpoint + "/healthz")
			if err == nil {
				res.Body.Close()
				return closeServer
			}
			select {
			case err := <-done:
				cancel()
				t.Fatalf("startup failed: %v", err)
			case <-time.After(15 * time.Millisecond):
			}
		}
		closeServer()
		t.Fatal("server did not become ready")
		return nil
	}
	call := func(args ...string) string {
		var stdout, stderr strings.Builder
		if code := RunCLI(args, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatal(stderr.String())
		}
		return stdout.String()
	}
	request := func(path, body, origin, binding string, status int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req, err := http.NewRequestWithContext(t.Context(), method, endpoint+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if binding != "" {
			req.Header.Set("X-Watcher-Web-Session", binding)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s returned %d, want %d", path, res.StatusCode, status)
		}
		var data struct{ Binding string }
		if path == "/api/dashboard/web/session" && status == 200 {
			if json.NewDecoder(res.Body).Decode(&data) != nil || data.Binding == "" {
				t.Fatal("missing session binding")
			}
		}
		return data.Binding
	}
	stop := run()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	request("/app", "", "", "", 200)
	request("/mini", "", "", "", 404)
	var login struct{ Code string }
	if json.Unmarshal([]byte(call("code")), &login) != nil || login.Code == "" {
		t.Fatal("missing login code")
	}
	const web = "/api/dashboard/web/"
	request(web+"login", login.Code, "https://other.invalid", "", 403)
	request(web+"login", login.Code, cfg.Origin, "", 204)
	request(web+"login", login.Code, cfg.Origin, "", 401)
	binding := request(web+"session", "{}", cfg.Origin, "", 200)
	request("/api/dashboard/load", "{}", cfg.Origin, binding, 200)
	call("web", "off")
	request("/app", "", "", "", 404)
	request("/api/dashboard/load", "{}", cfg.Origin, binding, 404)
	// Local CLI remains usable when every HTTP interface is off.
	target := strings.TrimSpace(call("channels", "connect", "slack"))
	if !strings.Contains(call("channels", "list"), "slack") {
		t.Fatal("missing connected destination")
	}
	call("channels", "disconnect", target)
	input := `{"Name":"example","CityID":1,"ServiceID":2,"NextDays":7,"CheckIntervalSeconds":600,"DoctorRules":{"Favorites":[7],"OnlyFavorites":true}}`
	var out, diagnostic strings.Builder
	if RunCLI([]string{"watches", "create"}, strings.NewReader(input), &out, &diagnostic) != 0 {
		t.Fatal(diagnostic.String())
	}
	var searches []struct {
		ID, ConfigVersion int64
		AutoBook          bool
	}
	if json.Unmarshal([]byte(call("watches", "list")), &searches) != nil || len(searches) != 1 || searches[0].AutoBook || searches[0].ConfigVersion != 1 {
		t.Fatal("expected a disarmed, versioned search")
	}
	for _, args := range [][]string{{"watches", "autobook", "1", "1", "on"}, {"watches", "pause", "1", "22"}, {"book", "1"}} {
		diagnostic.Reset()
		if RunCLI(args, strings.NewReader(""), io.Discard, &diagnostic) == 0 || diagnostic.Len() == 0 {
			t.Errorf("expected actionable error for %v", args)
		}
	}
	call("watches", "pause", "1", "1")
	call("web", "on")
	request(web+"session", "{}", cfg.Origin, "", 401)
	call("web", "off")
	stop()
	stop = nil
	stop = run()
	if !strings.Contains(call("watches", "list"), "paused") {
		t.Fatal("paused search lost on restart")
	}
	request("/app", "", "", "", 404)
	call("web", "on")
	request("/app", "", "", "", 200)
	// One public port, independent gates. Polling stays disabled during the test.
	stop()
	stop = nil
	t.Setenv("WATCHER_TELEGRAM", "disabled")
	t.Setenv("LUXMED_MINIAPP_URL", "https://watcher.invalid")
	t.Setenv("TELEGRAM_BOT_TOKEN", "42:unused")
	public, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg = public
	stop = run()
	call("web", "off")
	request("/mini", "", "", "", 200)
	request("/app", "", "", "", 404)
	request(web+"login", "invalid", cfg.Origin, "", 404)
	call("web", "on")
	call("mini", "off")
	request("/mini", "", "", "", 404)
	request("/app", "", "", "", 200)
	request("/api/dashboard/auth", "{}", cfg.Origin, "", 404)
}
