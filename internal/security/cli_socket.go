//go:build unix && !aix && !solaris

package security

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// CLISocket resolves the local operator socket next to the control socket.
// It shares the verified 0700 directory but never the control bearer path,
// so restricted MCP clients cannot reach operator commands.
func CLISocket() (string, error) {
	control, err := ControlSocket()
	if err != nil {
		return "", err
	}
	name := filepath.Join(filepath.Dir(control), "cli.sock")
	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return name, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSocket == 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", errors.New("unsafe private CLI socket")
	}
	return name, nil
}

// ListenCLI binds the private CLI socket. It removes an existing socket only
// when a connection attempt proves that no process is listening on it.
func ListenCLI() (net.Listener, error) {
	return listenPrivate(CLISocket())
}

func ListenControl() (net.Listener, error) {
	return listenPrivate(ControlSocket())
}

func listenPrivate(name string, err error) (net.Listener, error) {
	if err != nil {
		return nil, err
	}
	lock, err := os.Open(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	old, err := os.Lstat(name)
	if err == nil {
		if old.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("private socket address is not a socket")
		}
		conn, err := net.DialTimeout("unix", name, time.Second)
		if err == nil {
			conn.Close()
			return nil, errors.New("private socket is already in use")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		current, err := os.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !os.SameFile(old, current) {
			return nil, errors.New("private socket changed during startup")
		}
		if err := os.Remove(name); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", name)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(name, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
