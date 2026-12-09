package orders

import (
	"context"
	"errors"
	"fmt"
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

func TestBusyOnTimeout_OnlyTheServicesOwnTimeoutIsBusy(t *testing.T) {
	ownTimeout := fmt.Errorf("wait: %w", context.DeadlineExceeded)
	if got := busyOnTimeout(context.Background(), ownTimeout); !errors.Is(got, ErrBusy) {
		t.Fatalf("a timeout the service set itself: %v, want ErrBusy", got)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	for name, tc := range map[string]struct {
		ctx context.Context
		err error
	}{
		"caller canceled":     {canceled, context.Canceled},
		"caller's deadline":   {expired, context.DeadlineExceeded},
		"another error":       {context.Background(), errors.New("boom")},
		"caller deadline hit": {expired, fmt.Errorf("wait: %w", context.DeadlineExceeded)},
	} {
		if got := busyOnTimeout(tc.ctx, tc.err); got != tc.err {
			t.Errorf("%s: got %v, want the error unchanged", name, got)
		}
	}
}
