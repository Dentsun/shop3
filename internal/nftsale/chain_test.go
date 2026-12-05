package nftsale

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/x402"
)

type rpcError struct {
	msg  string
	data any
}

func (e rpcError) Error() string          { return e.msg }
func (e rpcError) ErrorData() interface{} { return e.data }

func selector(sig string) string { return hexutil.Encode(crypto.Keccak256([]byte(sig))[:4]) }

// The selectors are computed from the error signatures here, not from the ABI the code uses, so a typo in the ABI
// strings shows up.
func TestRevertOf_MapsTheTokensCustomErrors(t *testing.T) {
	for sig, want := range map[string]string{
		"InsufficientBalance()":      x402.CodeInsufficientFunds,
		"AuthorizationExpired()":     x402.CodeValidBefore,
		"AuthorizationNotYetValid()": x402.CodeValidAfter,
		"InvalidSignature()":         x402.CodeSignature,
		"InvalidRecipient()":         x402.CodeRecipient,
		"AuthorizationAlreadyUsed()": x402.CodeInvalidTransactionState,
	} {
		got := revertOf(rpcError{"execution reverted", selector(sig)})
		if got == nil || got.Reason != want {
			t.Errorf("%s: got %v, want %s", sig, got, want)
		}
	}
}

func TestRevertOf_OnlyARevertIsDefinite(t *testing.T) {
	if got := revertOf(rpcError{"execution reverted", "0x"}); got == nil || got.Reason != x402.CodeInvalidTransactionState {
		t.Fatalf("a bare revert: %v", got)
	}
	for name, err := range map[string]error{
		"nil":           nil,
		"plain":         errors.New("connection refused"),
		"rpc failure":   rpcError{"method not found", nil},
		"wrapped plain": fmt.Errorf("x: %w", errors.New("eof")),
	} {
		if got := revertOf(err); got != nil {
			t.Errorf("%s: got %v, want not a revert", name, got)
		}
	}
	if got := revertOf(fmt.Errorf("wrapped: %w", rpcError{"execution reverted", selector("InsufficientBalance()")})); got == nil || got.Reason != x402.CodeInsufficientFunds {
		t.Fatalf("a wrapped revert: %v", got)
	}
}

func TestScrub_NeverCarriesTheNodeURL(t *testing.T) {
	err := scrub("mint", errors.New(`Post "https://rpc.example/v2/hunter2": dial tcp: refused`))
	if got := err.Error(); got != "mint: chain RPC call failed" {
		t.Fatalf("got %q", got)
	}
}

func TestChainPaymentID_IsTheUUIDLeftPadded(t *testing.T) {
	got, err := chainPaymentID("pay_0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if hexutil.Encode(got[:]) != "0x00000000000000000000000000000000"+"0123456789abcdef0123456789abcdef" {
		t.Fatalf("got %x", got)
	}
	for _, bad := range []string{"", "pay_zz", "pay_01", "ord_0123456789abcdef0123456789abcdef"} {
		if _, err := chainPaymentID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestProductNumber_OnlyStampNN(t *testing.T) {
	if n, err := productNumber("stamp-07"); err != nil || n != 7 {
		t.Fatalf("got %d, %v", n, err)
	}
	for _, bad := range []string{"stamp-7", "stamp-007", "tee-black-m", "stamp-0a", ""} {
		if _, err := productNumber(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
