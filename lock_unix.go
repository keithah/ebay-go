//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package ebay

import (
	"os"
	"syscall"
	"time"
)

const (
	canLock     = true
	lockTimeout = 2 * time.Second
)

// lockDir takes an exclusive lock that other processes using this package
// respect, and returns the function that releases it. It locks the directory
// because the cookie file itself is replaced on every write. If it cannot get
// the lock within lockTimeout, or the drive has no locks, it goes on without.
func lockDir(dir string) (unlock func()) {
	f, err := os.Open(dir)
	if err != nil {
		return func() {}
	}
	for deadline := time.Now().Add(lockTimeout); ; time.Sleep(5 * time.Millisecond) {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if (err != syscall.EWOULDBLOCK && err != syscall.EINTR) || time.Now().After(deadline) {
			break
		}
	}
	// Closing the file releases the lock.
	return func() { _ = f.Close() }
}
