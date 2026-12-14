//go:build !linux

package app

func (*loginViewer) watchChildren() func() { return func() {} }
func (*loginViewer) reap()                 {}
