package orders

import (
	"context"
	"sync"
)

// Gate limits how many payment units (complete, ship and each reconciler unit) run at once. A unit holds a
// transaction and then waits on the acquirer, whose built-in mock takes a second connection, so letting at most
// half the pool in keeps payment units from starving one another. Checkout updates and cancels are not behind the
// gate; the bounded intent write in Complete covers them.
type Gate struct{ slots chan struct{} }

func newGate(n int) *Gate { return &Gate{slots: make(chan struct{}, n)} }

// gateSize is half the pool, and at least one.
func gateSize(maxConns int32) int { return max(1, int(maxConns)/2) }

// Acquire waits for a slot. release frees it and is safe to call more than once.
func (g *Gate) Acquire(ctx context.Context) (release func(), err error) {
	select {
	case g.slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-g.slots }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
