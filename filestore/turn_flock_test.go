//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package filestore

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentmemory"
)

// A process stopped at the head of the queue costs the store's writes one
// waiting goroutine and one descriptor between them, not one of each a write,
// and once it lets go the writes take turns again.
func TestAStoppedHeadOfTheQueueLeavesOneWaiter(t *testing.T) {
	dir := t.TempDir()
	head, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(head.Fd()), syscall.LOCK_EX); err != nil {
		t.Skipf("no flock here: %v", err)
	}
	s, err := Open(dir, WithLockTimeout(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	put := func() {
		t.Helper()
		if _, err := s.Put(t.Context(), agentmemory.Entry{Scope: "user", Name: "n", Content: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	before := runtime.NumGoroutine()
	for range 10 {
		put()
	}
	if n := runtime.NumGoroutine() - before; n > 1 {
		t.Errorf("ten writes left %d goroutines waiting, want one", n)
	}
	head.Close()
	for deadline := time.Now().Add(10 * time.Second); s.queued.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the waiter kept the turn nobody waits for")
		}
	}
	release, err := s.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !s.queued.Load() {
		t.Error("a write after it took no turn")
	}
	release()
	if s.queued.Load() {
		t.Error("the turn outlived the write")
	}
}
