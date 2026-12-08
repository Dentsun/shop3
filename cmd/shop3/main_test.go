package main

import (
	"strings"
	"testing"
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
