//go:build unix && !aix && !solaris

package app

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
)

func controlListener() (net.Listener, error) {
	name, err := security.ControlSocket()
	if err != nil {
		return nil, err
	}
	// Serialize probe, stale cleanup and bind across simultaneous restarts.
	dir, err := os.Open(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	old, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return net.Listen("unix", name)
	}
	if err != nil {
		return nil, err
	}
	if old.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("private control address is not a socket")
	}

	// Only ECONNREFUSED proves the previous owner is gone. Never remove a
	// replacement or a slow listener because a probe timed out.
	conn, err := net.DialTimeout("unix", name, time.Second)
	if err == nil {
		conn.Close()
		return nil, errors.New("private control socket is already in use")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return nil, err
	}
	current, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(old, current) {
		return nil, errors.New("private control socket changed during startup")
	}
	if err := os.Remove(name); err != nil {
		return nil, err
	}
	return net.Listen("unix", name)
}
