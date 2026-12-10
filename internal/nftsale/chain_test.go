package nftsale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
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

func TestProductNumber_OnlyCatNN(t *testing.T) {
	if n, err := productNumber("cat-07"); err != nil || n != 7 {
		t.Fatalf("got %d, %v", n, err)
	}
	for _, bad := range []string{"cat-7", "cat-007", "tee-black-m", "cat-0a", "stamp-07", ""} {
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

// rpcNode is a JSON-RPC node on httptest: answer gets each call's method and params and returns its result, or a
// JSON-RPC error object when rpcErr is set. Calls are served one at a time.
func rpcNode(t *testing.T, maxGasGwei uint64, answer func(method string, params []json.RawMessage) (result any, rpcErr map[string]any)) *EthChain {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		result, rpcErr := answer(req.Method, req.Params)
		mu.Unlock()
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}
		if rpcErr != nil {
			reply = map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": rpcErr}
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	key, _ := crypto.GenerateKey()
	chain, err := DialChain(context.Background(), srv.URL, key, 84532, common.Address{1}, common.Address{2}, ChainLimits{LogRange: 200, MaxGasGwei: maxGasGwei})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chain.Close)
	return chain
}

// A node that refuses a wide eth_getLogs range (Base's public RPC allows 200 blocks) must still find an old log.
func TestLogTx_FindsALogInAnOlderWindowWithBoundedRanges(t *testing.T) {
	const head, logBlock = 5000, 4650
	var widest uint64
	chain := rpcNode(t, 5, func(method string, params []json.RawMessage) (any, map[string]any) {
		switch method {
		case "eth_blockNumber":
			return hexutil.Uint64(head), nil
		case "eth_getLogs":
			var q struct{ FromBlock, ToBlock hexutil.Uint64 }
			_ = json.Unmarshal(params[0], &q)
			widest = max(widest, uint64(q.ToBlock-q.FromBlock)+1)
			if uint64(q.FromBlock) <= logBlock && logBlock <= uint64(q.ToBlock) {
				return []map[string]any{{
					"address": "0x5FbDB2315678afecb367f032d93F642f64180aa3", "topics": []string{}, "data": "0x",
					"blockNumber": hexutil.Uint64(logBlock), "transactionHash": common.Hash{0xab}, "transactionIndex": "0x0",
					"blockHash": common.Hash{0xcd}, "logIndex": "0x0", "removed": false,
				}}, nil
			}
			return []any{}, nil
		}
		return nil, nil
	})
	tx, err := chain.logTx(context.Background(), "test", common.Address{2}, nil)
	if err != nil || tx != (common.Hash{0xab}) {
		t.Fatalf("tx %s, err %v", tx, err)
	}
	if widest > 200 {
		t.Fatalf("asked the node for %d blocks at once", widest)
	}
}

func TestDialChain_RefusesAZeroLogRangeOrGasCap(t *testing.T) {
	key, _ := crypto.GenerateKey()
	if _, err := DialChain(context.Background(), "http://127.0.0.1:1", key, 84532, common.Address{1}, common.Address{2}, ChainLimits{LogRange: 0, MaxGasGwei: 5}); err == nil {
		t.Fatal("a zero log range was accepted")
	}
	if _, err := DialChain(context.Background(), "http://127.0.0.1:1", key, 84532, common.Address{1}, common.Address{2}, ChainLimits{LogRange: 100, MaxGasGwei: 0}); err == nil {
		t.Fatal("a zero gas cap was accepted")
	}
}

// sendNode answers the calls send makes. pending and mined are the wallet's nonces; estimateErr, when set, is the
// node's error for eth_estimateGas. sent counts eth_sendRawTransaction calls.
type sendNode struct {
	gasPrice       uint64
	pending, mined uint64
	estimateErr    map[string]any
	sent           int
	sentNonce      uint64
}

func (n *sendNode) answer(method string, params []json.RawMessage) (any, map[string]any) {
	switch method {
	case "eth_getTransactionCount":
		var tag string
		_ = json.Unmarshal(params[1], &tag)
		if tag == "pending" {
			return hexutil.Uint64(n.pending), nil
		}
		return hexutil.Uint64(n.mined), nil
	case "eth_estimateGas":
		if n.estimateErr != nil {
			return nil, n.estimateErr
		}
		return hexutil.Uint64(50_000), nil
	case "eth_gasPrice":
		return (*hexutil.Big)(new(big.Int).SetUint64(n.gasPrice)), nil
	case "eth_sendRawTransaction":
		var raw hexutil.Bytes
		_ = json.Unmarshal(params[0], &raw)
		var tx types.Transaction
		_ = tx.UnmarshalBinary(raw)
		n.sent++
		n.sentNonce = tx.Nonce()
		return tx.Hash(), nil
	case "eth_getTransactionReceipt":
		var h common.Hash
		_ = json.Unmarshal(params[0], &h)
		return map[string]any{
			"status": "0x1", "cumulativeGasUsed": "0x1", "gasUsed": "0x1", "logsBloom": types.Bloom{}, "logs": []any{},
			"transactionHash": h, "blockHash": common.Hash{1}, "blockNumber": "0x1", "transactionIndex": "0x0",
		}, nil
	}
	return nil, map[string]any{"code": -32601, "message": "method not found: " + method}
}

// errorString is the revert data of Solidity's require(cond, reason): Error(string)'s selector and the ABI-encoded
// reason, built here independently of the code under test.
func errorString(t *testing.T, reason string) string {
	t.Helper()
	str, _ := abi.NewType("string", "", nil)
	enc, err := abi.Arguments{{Type: str}}.Pack(reason)
	if err != nil {
		t.Fatal(err)
	}
	return selector("Error(string)") + hexutil.Encode(enc)[2:]
}

func TestSend_GasAboveCapWaitsAndSendsNothing(t *testing.T) {
	node := &sendNode{gasPrice: 5*gwei + 1, pending: 7, mined: 7}
	chain := rpcNode(t, 5, node.answer)
	_, err := chain.send(context.Background(), "test", common.Address{2}, nil)
	var rev *Revert
	if !errors.Is(err, ErrGasAboveCap) || !errors.Is(err, errWaiting) || errors.As(err, &rev) {
		t.Fatalf("got %v, want ErrGasAboveCap, a wait and not a revert", err)
	}
	if node.sent != 0 {
		t.Fatalf("sent %d transactions above the cap", node.sent)
	}

	node.estimateErr = map[string]any{"code": 3, "message": "execution reverted", "data": selector("InsufficientBalance()")}
	if _, err := chain.send(context.Background(), "test", common.Address{2}, nil); !errors.As(err, &rev) || rev.Reason != x402.CodeInsufficientFunds {
		t.Fatalf("a definite revert during a spike: got %v, want insufficient funds", err)
	}

	node.estimateErr, node.gasPrice = nil, 5*gwei
	if _, err := chain.send(context.Background(), "test", common.Address{2}, nil); err != nil || node.sent != 1 {
		t.Fatalf("at the cap: err %v, sent %d", err, node.sent)
	}
}

func TestSend_WalletNotIdleSendsNothing(t *testing.T) {
	node := &sendNode{gasPrice: gwei, pending: 4, mined: 3}
	chain := rpcNode(t, 5, node.answer)
	_, err := chain.send(context.Background(), "test", common.Address{2}, nil)
	var rev *Revert
	if !errors.Is(err, ErrWalletBusy) || !errors.Is(err, errWaiting) || errors.As(err, &rev) {
		t.Fatalf("got %v, want ErrWalletBusy, a wait and not a revert", err)
	}
	if node.sent != 0 {
		t.Fatalf("queued %d transactions behind one in flight", node.sent)
	}

	node.mined = 4
	if _, err := chain.send(context.Background(), "test", common.Address{2}, nil); err != nil || node.sent != 1 || node.sentNonce != 4 {
		t.Fatalf("idle: err %v, sent %d at nonce %d", err, node.sent, node.sentNonce)
	}
}

func TestSend_LogsAStuckWalletOnceAfterTenMinutes(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	node := &sendNode{gasPrice: gwei, pending: 4, mined: 3}
	chain := rpcNode(t, 5, node.answer)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	chain.now = func() time.Time { return now }
	stuckLogs := func() int { return strings.Count(logs.String(), `"level":"ERROR"`) }
	try := func(at time.Duration) {
		now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC).Add(at)
		_, _ = chain.send(context.Background(), "test", common.Address{2}, nil)
	}

	try(0)
	try(9 * time.Minute)
	if stuckLogs() != 0 {
		t.Fatalf("logged before ten minutes: %s", logs.String())
	}
	try(10 * time.Minute)
	try(30 * time.Minute)
	if stuckLogs() != 1 {
		t.Fatalf("want one error log after ten minutes, got %d: %s", stuckLogs(), logs.String())
	}
	node.mined = 4
	try(31 * time.Minute)
	node.pending = 5
	try(32 * time.Minute)
	try(41 * time.Minute)
	if stuckLogs() != 1 {
		t.Fatalf("a new stuck transaction logged before its own ten minutes: %s", logs.String())
	}
	try(42 * time.Minute)
	if stuckLogs() != 2 {
		t.Fatalf("want a second log for the second stuck transaction, got %d", stuckLogs())
	}
}

// The strings are Circle's FiatToken v2.2.0 (github.com/circlefin/stablecoin-evm, tag v2.2.0): EIP3009.sol,
// ECRecover.sol (its signature checks run inside transferWithAuthorization) and FiatTokenV1.sol's _transfer.
func TestRevertOf_DecodesErrorStringReasons(t *testing.T) {
	for reason, want := range map[string]string{
		"FiatTokenV2: authorization is not yet valid":    x402.CodeValidAfter,
		"FiatTokenV2: authorization is expired":          x402.CodeValidBefore,
		"FiatTokenV2: invalid signature":                 x402.CodeSignature,
		"ECRecover: invalid signature":                   x402.CodeSignature,
		"ECRecover: invalid signature 's' value":         x402.CodeSignature,
		"ECRecover: invalid signature 'v' value":         x402.CodeSignature,
		"ECRecover: invalid signature length":            x402.CodeSignature,
		"ERC20: transfer amount exceeds balance":         x402.CodeInsufficientFunds,
		"FiatTokenV2: authorization is used or canceled": x402.CodeInvalidTransactionState,
		"Pausable: paused":                               x402.CodeInvalidTransactionState,
		"":                                               x402.CodeInvalidTransactionState,
	} {
		got := revertOf(rpcError{"execution reverted: " + reason, errorString(t, reason)})
		if got == nil || got.Reason != want {
			t.Errorf("%q: got %v, want %s", reason, got, want)
		}
	}
	panicData := selector("Panic(uint256)") + fmt.Sprintf("%064x", 0x11)
	if got := revertOf(rpcError{"execution reverted", panicData}); got == nil || got.Reason != x402.CodeInvalidTransactionState {
		t.Fatalf("a panic: got %v", got)
	}
}

// Circle's token says "not yet valid" with a string, not a custom error: the settlement must read it as the clock-lag
// wait (TestAdvance_ChainClockBehindValidAfterWaits covers the service's side), and nothing is sent.
func TestSettle_NotYetValidAuthorizationWaits(t *testing.T) {
	const reason = "FiatTokenV2: authorization is not yet valid"
	node := &sendNode{gasPrice: gwei, pending: 1, mined: 1, estimateErr: map[string]any{
		"code": 3, "message": "execution reverted: " + reason, "data": errorString(t, reason),
	}}
	chain := rpcNode(t, 5, node.answer)
	_, err := chain.Settle(context.Background(), SettleRequest{
		Authorization: x402.Authorization{
			From: common.Address{3}, To: common.Address{4}, Value: big.NewInt(1), ValidAfter: big.NewInt(0),
			ValidBefore: big.NewInt(2_000_000_000),
		},
		Signature: make([]byte, 65),
	})
	var rev *Revert
	if !errors.As(err, &rev) || rev.Reason != x402.CodeValidAfter {
		t.Fatalf("got %v, want a %s revert", err, x402.CodeValidAfter)
	}
	if node.sent != 0 {
		t.Fatalf("sent %d transactions", node.sent)
	}
}

func TestSend_LogsAGasSpikeOncePerSpike(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	node := &sendNode{gasPrice: 6 * gwei, pending: 1, mined: 1}
	chain := rpcNode(t, 5, node.answer)
	try := func() { _, _ = chain.send(context.Background(), "test", common.Address{2}, nil) }
	warns := func() int { return strings.Count(logs.String(), `"level":"WARN"`) }

	try()
	try()
	if warns() != 1 {
		t.Fatalf("want one warning for a spike, got %d: %s", warns(), logs.String())
	}
	if !strings.Contains(logs.String(), `"gas_price_wei":"6000000000"`) || !strings.Contains(logs.String(), `"cap_wei":"5000000000"`) {
		t.Fatalf("the warning must carry the price and the cap: %s", logs.String())
	}
	node.gasPrice = 5 * gwei
	try()
	node.gasPrice = 7 * gwei
	try()
	if warns() != 2 {
		t.Fatalf("want a second warning for a second spike, got %d", warns())
	}
}
