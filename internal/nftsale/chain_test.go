package nftsale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ethereum/go-ethereum/common"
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

func TestLogWindows_NewestFirstAndNeverWiderThanTheNodeAllows(t *testing.T) {
	for name, tc := range map[string]struct {
		head, lookback, size uint64
		want                 [][2]uint64
	}{
		"splits the lookback":        {head: 1000, lookback: 250, size: 100, want: [][2]uint64{{901, 1000}, {801, 900}, {750, 800}}},
		"one window when it fits":    {head: 1000, lookback: 50, size: 100, want: [][2]uint64{{950, 1000}}},
		"stops at genesis":           {head: 120, lookback: 10_000, size: 100, want: [][2]uint64{{21, 120}, {0, 20}}},
		"a chain younger than size":  {head: 5, lookback: 10_000, size: 100, want: [][2]uint64{{0, 5}}},
		"a single block window size": {head: 2, lookback: 10, size: 1, want: [][2]uint64{{2, 2}, {1, 1}, {0, 0}}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := logWindows(tc.head, tc.lookback, tc.size); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A node that refuses a wide eth_getLogs range (Base's public RPC allows 200 blocks) must still find an old log.
func TestLogTx_FindsALogInAnOlderWindowWithBoundedRanges(t *testing.T) {
	const head, logBlock = 5000, 4650
	var widest uint64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var result any
		switch req.Method {
		case "eth_blockNumber":
			result = hexutil.Uint64(head)
		case "eth_getLogs":
			var q struct{ FromBlock, ToBlock hexutil.Uint64 }
			_ = json.Unmarshal(req.Params[0], &q)
			widest = max(widest, uint64(q.ToBlock-q.FromBlock)+1)
			result = []any{}
			if uint64(q.FromBlock) <= logBlock && logBlock <= uint64(q.ToBlock) {
				result = []map[string]any{{
					"address": "0x5FbDB2315678afecb367f032d93F642f64180aa3", "topics": []string{}, "data": "0x",
					"blockNumber": hexutil.Uint64(logBlock), "transactionHash": common.Hash{0xab}, "transactionIndex": "0x0",
					"blockHash": common.Hash{0xcd}, "logIndex": "0x0", "removed": false,
				}}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer srv.Close()
	key, _ := crypto.GenerateKey()
	chain, err := DialChain(context.Background(), srv.URL, key, 84532, common.Address{1}, common.Address{2}, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Close()
	tx, err := chain.logTx(context.Background(), "test", common.Address{2}, nil)
	if err != nil || tx != (common.Hash{0xab}) {
		t.Fatalf("tx %s, err %v", tx, err)
	}
	if widest > 200 {
		t.Fatalf("asked the node for %d blocks at once", widest)
	}
}

func TestDialChain_RefusesAZeroLogRange(t *testing.T) {
	key, _ := crypto.GenerateKey()
	if _, err := DialChain(context.Background(), "http://127.0.0.1:1", key, 84532, common.Address{1}, common.Address{2}, 0); err == nil {
		t.Fatal("a zero log range was accepted")
	}
}
