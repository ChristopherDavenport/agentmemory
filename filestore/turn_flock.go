//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package filestore

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"time"
)

// waitTurn queues the writers of the store's directory, so that the one that
// has just written does not take the lock again ahead of those that sleep
// between two looks at it. It holds an flock(2) on the directory, which
// leaves no file behind and which the kernel drops with the process. The
// returned function ends the turn.
//
// A turn is an order and no permission, since the lock file alone excludes:
// a writer goes on without one when ctx ends, when the file system has no
// flock, and after the lock timeout, so that a stopped process at the head of
// the queue does not hold up the rest, who then find its lock or none. The
// kernel's wait cannot be ended, so its goroutine stays until the turn comes
// and then gives it up; until then the store's writes ask for no other.
func (s *Store) waitTurn(ctx context.Context) func() {
	if !s.queued.CompareAndSwap(false, true) {
		return func() {}
	}
	f, err := os.Open(s.dir)
	if err != nil {
		s.queued.Store(false)
		return func() {}
	}
	end := func() {
		f.Close()
		s.queued.Store(false)
	}
	// settled is set by whichever comes first, the turn or giving it up.
	var settled atomic.Bool
	came := make(chan struct{})
	go func() {
		for syscall.Flock(int(f.Fd()), syscall.LOCK_EX) == syscall.EINTR {
		}
		if !settled.CompareAndSwap(false, true) {
			end()
			return
		}
		close(came)
	}()
	timer := time.NewTimer(s.lockTimeout)
	defer timer.Stop()
	select {
	case <-came:
		return end
	case <-ctx.Done():
	case <-timer.C:
	}
	if settled.CompareAndSwap(false, true) {
		return func() {}
	}
	return end
}
