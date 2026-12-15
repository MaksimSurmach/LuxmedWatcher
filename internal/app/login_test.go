package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestLocalProfilesNeedNoWorker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profiles")
	for _, k := range []string{"LUXMED_BROWSER_MODE", "LUXMED_BROWSER_ROUTES", "LUXMED_BROWSER_ACCOUNT_IDS", "LUXMED_BROWSER_SHARED", "LUXMED_WORKER_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("LUXMED_PROFILE_DIR", dir)
	t.Setenv("ADMIN_TELEGRAM_IDS", "42,77")
	cfg := Config{MiniAppURL: "https://miniapp.test"}
	if err := cfg.configureBrowser(); err != nil {
		t.Fatal(err)
	}
	if cfg.ProfileDir != dir || len(cfg.BrowserRoutes) != 3 || cfg.BrowserWorkerKey != "" {
		t.Fatal("missing local profile routes")
	}
	for _, route := range cfg.BrowserRoutes {
		if route.API != "" || route.Viewer != "" {
			t.Fatal("unexpected external worker")
		}
	}
	v := &loginViewer{dir: dir, guards: map[int64]*sync.Mutex{42: {}}}
	r := httptest.NewRequest("GET", "/vnc", nil)
	res := httptest.NewRecorder()
	v.serve(res, r, 42)
	if res.Code != 400 {
		t.Fatalf("invalid upgrade: %d", res.Code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("profile accessed before upgrade")
	}
}

// Exercise the real Go helper lifecycle with a small offline socket peer.
// The Playwright suite covers the browser side separately.
func TestLoginChildStopsOnRevocation(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("requires node")
	}
	t.Chdir(t.TempDir())
	t.Setenv("APP_MASTER_KEY", "must-not-pass")
	t.Setenv("TELEGRAM_BOT_TOKEN", "must-not-pass")
	t.Setenv("TMPDIR", "/tmp")
	if err := os.MkdirAll("tools/browser-session", 0700); err != nil {
		t.Fatal(err)
	}
	const stub = `
import {createServer} from 'node:http';
import {createHash} from 'node:crypto';
import {writeFileSync} from 'node:fs';
const env=process.env;
if (env.APP_MASTER_KEY || env.TELEGRAM_BOT_TOKEN || env.LUXMED_PROFILE_ID !== '42') process.exit(1);
process.on('SIGTERM',()=>{writeFileSync(env.LUXMED_PROFILE_DIR+'/closed','');process.exit()});
createServer().on('upgrade',(r,s)=>{
 if (r.url!=='/vnc' || r.headers['sec-websocket-protocol']!=='binary') return s.destroy();
 const key=createHash('sha1').update(r.headers['sec-websocket-key']+'258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64');
 s.write('HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Protocol: binary\r\nSec-WebSocket-Accept: '+key+'\r\n\r\n');
}).listen(env.LUXMED_LOGIN_SOCKET,()=>console.log("ready"));`
	if err := os.WriteFile("tools/browser-session/login.mjs", []byte(stub), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "profiles")
	guard := new(sync.Mutex)
	v := &loginViewer{dir: dir, guards: map[int64]*sync.Mutex{42: guard}}
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		v.serve(w, r.WithContext(ctx), 42)
	}))
	defer server.Close()
	c, _, err := websocket.Dial(ctx, server.URL+"/vnc", &websocket.DialOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if guard.TryLock() {
		guard.Unlock()
		t.Fatal("profile unlocked during login")
	}
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("login did not drain")
	}
	if !guard.TryLock() {
		t.Fatal("profile still locked")
	}
	defer guard.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "closed")); err != nil {
		t.Fatal("helper was not allowed to finish")
	}
}

func TestLoginMissingNodeSafeDiagnostic(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	t.Setenv("PATH", t.TempDir())
	v := loginViewer{dir: filepath.Join(t.TempDir(), "private-test-path"), guards: map[int64]*sync.Mutex{42: {}}}
	r := httptest.NewRequest("GET", "/vnc", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	res := httptest.NewRecorder()
	v.serve(res, r, 42)
	if res.Code != 503 || !strings.Contains(logs.String(), "stage=helper_start") || strings.Contains(logs.String(), "private-test-path") || strings.Contains(res.Body.String(), "helper_start") {
		t.Fatal("login diagnostic must contain only a safe stage")
	}
}
