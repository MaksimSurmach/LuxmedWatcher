//go:build !unix || aix || solaris

package security

import (
	"errors"
	"net"
)

func CLISocket() (string, error) {
	return "", errors.New("private CLI socket requires Unix")
}

func ListenControl() (net.Listener, error) { return nil, errors.New("private control requires Unix") }
func ListenCLI() (net.Listener, error) {
	return nil, errors.New("private CLI socket requires Unix")
}
