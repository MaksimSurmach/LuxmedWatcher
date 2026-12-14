//go:build unix && !aix && !solaris

package app

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
)

func TestControlListener(t *testing.T) {
	// Keep the full socket name below sockaddr_un's path limit on macOS.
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
	private := filepath.Dir(name)
	if info, err := os.Stat(private); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("control directory is not private")
	}
	reject := func() {
		t.Helper()
		if ln, err := controlListener(); err == nil {
			ln.Close()
			t.Fatal("occupied or unsafe path accepted")
		}
	}
	first, err := controlListener()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	reject()
	conn, err := net.Dial("unix", name)
	if err != nil {
		t.Fatal("original listener no longer reachable", err)
	}
	conn.Close()
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	first.Close()
	second, err := controlListener()
	if err != nil {
		t.Fatal("stale socket not recovered", err)
	}
	second.Close()

	if err := os.WriteFile(name, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	reject()
	if data, err := os.ReadFile(name); err != nil || string(data) != "keep" {
		t.Fatal("clobbered unrelated file")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", name); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0755); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Remove(private); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, private); err != nil {
		t.Fatal(err)
	}
	reject()
}
