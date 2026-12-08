package nftsale

import (
	"errors"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/clock"
)

func TestReconcile_BackoffResetsOnSuccess(t *testing.T) {
	clk := clock.NewFake(time.Unix(1_800_000_000, 0))
	s := NewService(nil, clk, nil, nil, Config{})
	rpcDown := errors.New("rpc down")

	s.noteUnit("pay_a", rpcDown)
	clk.Advance(5 * time.Second)
	s.noteUnit("pay_a", rpcDown) // the second failure waits 10 seconds
	clk.Advance(5 * time.Second)
	if s.due("pay_a") {
		t.Fatal("a second failure must double the wait")
	}
	s.noteUnit("pay_a", nil)
	if !s.due("pay_a") {
		t.Fatal("a success must end the backoff")
	}
	s.noteUnit("pay_a", rpcDown)
	clk.Advance(5 * time.Second)
	if !s.due("pay_a") {
		t.Fatal("after a success the wait starts again at 5 seconds")
	}

	s.noteUnit("pay_b", errWaiting)
	if !s.due("pay_b") {
		t.Fatal("a payment waiting on the chain is not a failed unit")
	}

	s.noteUnit("pay_c", rpcDown)
	s.keepBackoff(nil)
	if !s.due("pay_c") || len(s.backoff) != 0 {
		t.Fatal("a payment no longer open must lose its backoff")
	}
}
