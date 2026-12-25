// Package activity tracks database work so a restart can wait for it.
package activity

import (
	"context"
	"sync"
)

// Gate counts running operations. Once closed, it admits no new ones.
// The zero value is open. A nil Gate is always open.
type Gate struct {
	mu     sync.Mutex
	active int
	closed bool
	idle   chan struct{}
}

// Enter registers an operation and reports whether it may run.
// Every successful Enter needs one Exit.
func (g *Gate) Enter() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.active++
	return true
}

func (g *Gate) Exit() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.active == 0 && g.idle != nil {
		g.closed = true
		close(g.idle)
		g.idle = nil
	}
}

// CloseWhenIdle blocks until no operation is running, then closes the gate in
// the same step, so nothing can start between the two. New operations are still
// admitted while it waits. If ctx ends first, the gate stays open.
func (g *Gate) CloseWhenIdle(ctx context.Context) error {
	g.mu.Lock()
	if g.active == 0 {
		g.closed = true
		g.mu.Unlock()
		return nil
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.idle = nil
	return ctx.Err()
}

// Close refuses new operations immediately.
func (g *Gate) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}
