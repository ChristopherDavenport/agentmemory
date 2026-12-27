//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package filestore

import "context"

// waitTurn queues nobody where the standard library has no flock.
func (s *Store) waitTurn(context.Context) func() { return func() {} }
