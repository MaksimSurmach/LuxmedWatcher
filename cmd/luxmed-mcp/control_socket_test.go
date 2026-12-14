//go:build unix

package main

import (
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
)

func TestDefaultControlUsesOnlySocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "lmw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	name, err := security.ControlSocket()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", name)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("cd", 32)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.URL.Path != "/v1/workspace" {
			t.Error("wrong control request")
		}
		w.WriteHeader(204)
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	defer func() { srv.Close(); <-done }()
	c, err := newCore("", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.do(t.Context(), "GET", "/v1/workspace", nil); err != nil {
		t.Fatal(err)
	}
	c.hc.CloseIdleConnections()
	if err := os.Rename(name, name+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(name+".real", name); err != nil {
		t.Fatal(err)
	}
	if _, err := c.do(t.Context(), "GET", "/v1/workspace", nil); err == nil {
		t.Fatal("sent credential through socket symlink")
	}
}
