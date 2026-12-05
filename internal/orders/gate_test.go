package orders

import (
	"context"
	"testing"
	"time"
)

func TestGate_LimitsConcurrentHolders(t *testing.T) {
	g := newGate(2)
	ctx := context.Background()
	r1, _ := g.Acquire(ctx)
	r2, _ := g.Acquire(ctx)

	blocked, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := g.Acquire(blocked); err == nil {
		t.Fatal("a third holder got in")
	}
	r1()
	r1() // releasing twice must not free a second slot
	r3, err := g.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Acquire(blocked); err == nil {
		t.Fatal("double release freed an extra slot")
	}
	r2()
	r3()
}

func TestNewGate_SizeIsHalfThePoolAndAtLeastOne(t *testing.T) {
	for conns, want := range map[int32]int{1: 1, 2: 1, 3: 1, 4: 2, 10: 5} {
		if got := gateSize(conns); got != want {
			t.Fatalf("%d connections: %d slots, want %d", conns, got, want)
		}
	}
}
