package app

import (
	"os"
	"os/signal"
	"syscall"
)

// Catch late exits after the last login helper has already returned.
func (v *loginViewer) watchChildren() func() {
	if os.Getpid() != 1 {
		return func() {}
	}
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range exits {
			v.reap()
		}
	}()
	return func() {
		signal.Stop(exits)
		close(exits)
		<-done
	}
}

// As container PID 1 we inherit Chromium's orphaned children. Never race
// exec.Cmd.Wait for another user's active helper.
func (v *loginViewer) reap() {
	if os.Getpid() != 1 || !v.children.TryLock() {
		return
	}
	defer v.children.Unlock()
	for {
		pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
		if pid <= 0 || err != nil {
			return
		}
	}
}
