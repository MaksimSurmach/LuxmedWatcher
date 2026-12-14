//go:build !unix

package security

import "errors"

func ControlSocket() (string, error) {
	return "", errors.New("private control socket requires Unix")
}
