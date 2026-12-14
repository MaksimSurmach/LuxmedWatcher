//go:build unix

package security

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ControlSocket resolves the same private address for Watcher and its MCP
// client. Never follow a socket symlink with the bearer credential.
func ControlSocket() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(cache); err == nil && !info.IsDir() {
		return "", errors.New("unsafe private control cache directory")
	}
	dir := filepath.Join(cache, "luxmed-watcher")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", errors.New("private control directory must be owned by this user with mode 0700")
	}
	name := filepath.Join(dir, "control.sock")
	socket, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return name, nil
	}
	if err != nil {
		return "", err
	}
	if socket.Mode()&os.ModeSocket == 0 || int(socket.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", errors.New("unsafe private control socket")
	}
	return name, nil
}
