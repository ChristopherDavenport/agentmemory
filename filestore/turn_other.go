//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package filestore

import (
	"context"
	"time"
)

// waitTurn queues nobody where the standard library has no flock.
func waitTurn(context.Context, string, time.Duration) func() { return func() {} }
