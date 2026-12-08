package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckHostedChainID_Refuses31337(t *testing.T) {
	if err := checkHostedChainID(true, 31337); err == nil || !strings.Contains(err.Error(), "SHOP3_CHAIN_RPC_URL") {
		t.Fatalf("hosted on the local chain: want an error naming SHOP3_CHAIN_RPC_URL, got %v", err)
	}
	if err := checkHostedChainID(true, 84532); err != nil {
		t.Fatalf("hosted on Base Sepolia: %v", err)
	}
	if err := checkHostedChainID(false, 31337); err != nil {
		t.Fatalf("local on Anvil: %v", err)
	}
}

func TestWaitBounded_ReturnsWhenAReconcilerIgnoresCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	loops := reconcilers{}
	loops.Go("obedient", func() { <-ctx.Done() })
	loops.Go("hung", func() { <-hung })
	cancel()

	start := time.Now()
	running := waitBounded(loops, 100*time.Millisecond)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("waited %s, want about the 100ms bound", took)
	}
	if !slices.Equal(running, []string{"hung"}) {
		t.Fatalf("still running: %v, want [hung]", running)
	}
	if running := waitBounded(reconcilers{"done": closedChan()}, time.Hour); running != nil {
		t.Fatalf("all stopped, still running: %v", running)
	}
}

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}
