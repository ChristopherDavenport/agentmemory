//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package filestore

import (
	"context"
	"os"
	"syscall"
	"time"
)

// waitTurn queues the writers of the store at dir, so that the one that
// has just written does not take the lock again ahead of those that sleep
// between two looks at it. It holds an flock(2) on the directory, which
// leaves no file behind and which the kernel drops with the process. The
// returned function ends the turn.
//
// A turn is an order and no permission, since the lock file alone excludes:
// a writer goes on without one when ctx ends, when the file system has no
// flock, and after timeout, so that a stopped process at the head of the
// queue does not hold up the rest, who then find its lock or none.
func waitTurn(ctx context.Context, dir string, timeout time.Duration) func() {
	f, err := os.Open(dir)
	if err != nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		for syscall.Flock(int(f.Fd()), syscall.LOCK_EX) == syscall.EINTR {
		}
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return func() { f.Close() }
	case <-ctx.Done():
	case <-timer.C:
	}
	go func() {
		<-done
		f.Close()
	}()
	return func() {}
}
