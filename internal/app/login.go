package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The authenticated viewer owns the helper and holds the same profile lock
// as portal requests until Chromium has flushed the updated session.
type loginViewer struct {
	dir      string
	guards   map[int64]*sync.Mutex
	children sync.RWMutex
}

func (v *loginViewer) serve(w http.ResponseWriter, r *http.Request, id int64) {
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	upgrade := false
	for token := range strings.SplitSeq(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			upgrade = true
			break
		}
	}
	if r.Method != "GET" || !upgrade ||
		!strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		r.Header.Get("Sec-WebSocket-Version") != "13" || err != nil || len(key) != 16 {
		http.Error(w, "invalid websocket", http.StatusBadRequest)
		return
	}
	guard := v.guards[id]
	if guard == nil || !guard.TryLock() {
		http.Error(w, "profile unavailable", http.StatusConflict)
		return
	}
	defer guard.Unlock()
	unavailable := func() { http.Error(w, "login unavailable", http.StatusServiceUnavailable) }
	if os.MkdirAll(v.dir, 0700) != nil {
		unavailable()
		return
	}
	if info, err := os.Lstat(v.dir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		unavailable()
		return
	}
	dir, err := os.MkdirTemp("", "lm-")
	if err != nil {
		unavailable()
		return
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "login.sock")
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	cmd := exec.CommandContext(ctx, "node", "tools/browser-session/login.mjs")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "NODE_ENV=production",
		"PLAYWRIGHT_BROWSERS_PATH=" + os.Getenv("PLAYWRIGHT_BROWSERS_PATH"),
		"LUXMED_PROFILE_DIR=" + v.dir, "LUXMED_PROFILE_ID=" + strconv.FormatInt(id, 10), "LUXMED_LOGIN_SOCKET=" + socket,
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 20 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		unavailable()
		return
	}
	v.children.RLock()
	if err := cmd.Start(); err != nil {
		v.children.RUnlock()
		unavailable()
		return
	}
	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line == "ready\n"
	}()
	defer func() {
		stop()
		_ = cmd.Wait()
		v.children.RUnlock()
		v.reap()
	}()
	select {
	case ok := <-ready:
		if !ok {
			unavailable()
			return
		}
	case <-ctx.Done():
		return
	case <-time.After(10 * time.Second):
		unavailable()
		return
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}, ResponseHeaderTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	proxy := httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Scheme, req.Out.URL.Host, req.Out.URL.Path = "http", "localhost", "/vnc"
			req.Out.URL.RawPath, req.Out.URL.RawQuery = "", ""
			req.Out.Host = "localhost"
		},
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) { unavailable() },
	}
	proxy.ServeHTTP(w, r)
}
