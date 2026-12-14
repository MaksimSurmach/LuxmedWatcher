package app

import (
	"os"
	"syscall"
)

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
