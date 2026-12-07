//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package ebay

import "time"

const (
	canLock     = false
	lockTimeout = time.Duration(0)
)

func lockDir(string) (unlock func()) { return func() {} }
