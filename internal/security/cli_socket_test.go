//go:build unix && !aix && !solaris

package security

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateListeners(t *testing.T) {
	for _, tc := range []struct {
		name    string
		address func() (string, error)
		listen  func() (net.Listener, error)
	}{{"control", ControlSocket, ListenControl}, {"cli", CLISocket, ListenCLI}} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the socket name below sockaddr_un's limit on macOS.
			dir, err := os.MkdirTemp("/tmp", "lmc-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			t.Setenv("HOME", dir)
			t.Setenv("XDG_CACHE_HOME", dir)
			name, err := tc.address()
			if err != nil {
				t.Fatal(err)
			}
			control, _ := ControlSocket()
			if (tc.name == "cli" && name == control) || filepath.Dir(name) != filepath.Dir(control) {
				t.Fatal("CLI socket must be a distinct sibling of the control socket")
			}
			reject := func() {
				t.Helper()
				if ln, err := tc.listen(); err == nil {
					ln.Close()
					t.Fatal("occupied or unsafe path accepted")
				}
			}
			first, err := tc.listen()
			if err != nil {
				t.Fatal(err)
			}
			if info, err := os.Lstat(name); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("CLI socket is not private")
			}
			reject()
			conn, err := net.Dial("unix", name)
			if err != nil {
				t.Fatal("live listener was removed", err)
			}
			conn.Close()
			first.(*net.UnixListener).SetUnlinkOnClose(false)
			first.Close()
			second, err := tc.listen()
			if err != nil {
				t.Fatal("stale socket not recovered", err)
			}
			second.Close()
			if _, err := os.Lstat(name); !os.IsNotExist(err) {
				t.Fatal("closed listener left its socket")
			}

			if err := os.WriteFile(name, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			reject()
			if data, err := os.ReadFile(name); err != nil || string(data) != "keep" {
				t.Fatal("clobbered unrelated file")
			}
			os.Remove(name)
			if err := os.Symlink("missing", name); err != nil {
				t.Fatal(err)
			}
			reject()
			os.Remove(name)
			if err := os.Chmod(filepath.Dir(name), 0755); err != nil {
				t.Fatal(err)
			}
			reject()
			if err := os.Remove(filepath.Dir(name)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir, filepath.Dir(name)); err != nil {
				t.Fatal(err)
			}
			reject()
		})
	}
}
