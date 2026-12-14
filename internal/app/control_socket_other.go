//go:build !unix || aix || solaris

package app

import (
	"errors"
	"net"
)

func controlListener() (net.Listener, error) {
	return nil, errors.New("private control requires Unix socket and directory locking support")
}
