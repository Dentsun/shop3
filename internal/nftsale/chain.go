package nftsale

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/Dentsun/shop3/internal/x402"
)

// SettleRequest is a signed EIP-3009 authorization ready to submit. Signature is the 65-byte form with v 27 or 28.
type SettleRequest struct {
	x402.Authorization
	Signature []byte
}

// Revert means the chain refused a transaction for a definite reason, before it changed anything. Reason is an
// x402 error code. A transport or RPC failure is not a Revert: its outcome is unknown.
type Revert struct{ Reason string }

func (r *Revert) Error() string { return "transaction reverted: " + r.Reason }

var (
	// ErrGasAboveCap means the suggested gas price is above the shop's cap: nothing was sent and the payment waits
	// for the price to fall (ADR 0047).
	ErrGasAboveCap = fmt.Errorf("gas price above the cap: %w", errWaiting)
	// ErrWalletBusy means the shop wallet has a transaction in flight: nothing was sent, because a new one would queue
	// behind it. A stuck one is replaced by hand at its nonce (ADR 0047).
	ErrWalletBusy = fmt.Errorf("shop wallet has a transaction in flight: %w", errWaiting)
)

// Chain is what the sale needs from the chain. Every method honours ctx. Calls that send a transaction wait for
// its receipt (one confirmation). An error that is not a *Revert leaves the outcome unknown.
type Chain interface {
	// AuthorizationUsed reads the token's authorizationState(from, nonce).
	AuthorizationUsed(ctx context.Context, from common.Address, nonce [32]byte) (bool, error)
	// AuthorizationTx finds the transaction that used the authorization, from its AuthorizationUsed log, and reports
	// whether that same transaction moved value of the token from from to to. Anyone can submit an authorization,
	// and a payer may sign two with one nonce, so a used nonce alone does not say the shop was paid.
	AuthorizationTx(ctx context.Context, from common.Address, nonce [32]byte, to common.Address, value *big.Int) (tx common.Hash, paid bool, err error)
	// HeadTime is the timestamp of the chain's latest block. An authorization is expired for good only once it is
	// at or past validBefore: every later block is stamped no earlier.
	HeadTime(ctx context.Context) (time.Time, error)
	// WalletIdle reports that the shop wallet has no transaction in flight (pending nonce equals the mined nonce).
	WalletIdle(ctx context.Context) (bool, error)
	// Settle submits transferWithAuthorization from the shop wallet.
	Settle(ctx context.Context, req SettleRequest) (common.Hash, error)
	// TokenOfPayment reads ShopNFT.tokenOfPayment; zero means the payment has not minted.
	TokenOfPayment(ctx context.Context, paymentID [32]byte) (*big.Int, error)
	// MintedTx finds the transaction that minted for the payment, from its Minted log.
	MintedTx(ctx context.Context, paymentID [32]byte) (common.Hash, error)
	// Mint submits ShopNFT.mint from the shop wallet and returns the new token and its transaction.
	Mint(ctx context.Context, to common.Address, productNumber uint64, paymentID [32]byte) (*big.Int, common.Hash, error)
	// ProductOf reads ShopNFT.productOf; zero means no such token.
	ProductOf(ctx context.Context, tokenID *big.Int) (*big.Int, error)
}

// The ABI is hand-written down to what the shop calls (ADR 0024); there are no generated bindings.
const (
	usdcABIJSON = `[
{"type":"function","name":"transferWithAuthorization","stateMutability":"nonpayable","inputs":[
 {"name":"from","type":"address"},{"name":"to","type":"address"},{"name":"value","type":"uint256"},
 {"name":"validAfter","type":"uint256"},{"name":"validBefore","type":"uint256"},{"name":"nonce","type":"bytes32"},
 {"name":"v","type":"uint8"},{"name":"r","type":"bytes32"},{"name":"s","type":"bytes32"}],"outputs":[]},
{"type":"function","name":"authorizationState","stateMutability":"view","inputs":[{"name":"","type":"address"},{"name":"","type":"bytes32"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"event","name":"Transfer","anonymous":false,"inputs":[{"name":"from","type":"address","indexed":true},{"name":"to","type":"address","indexed":true},{"name":"value","type":"uint256","indexed":false}]},
{"type":"event","name":"AuthorizationUsed","anonymous":false,"inputs":[{"name":"authorizer","type":"address","indexed":true},{"name":"nonce","type":"bytes32","indexed":true}]},
{"type":"error","name":"AuthorizationNotYetValid","inputs":[]},
{"type":"error","name":"AuthorizationExpired","inputs":[]},
{"type":"error","name":"AuthorizationAlreadyUsed","inputs":[]},
{"type":"error","name":"InvalidSignature","inputs":[]},
{"type":"error","name":"InvalidRecipient","inputs":[]},
{"type":"error","name":"InsufficientBalance","inputs":[]}]`
	nftABIJSON = `[
{"type":"function","name":"mint","stateMutability":"nonpayable","inputs":[{"name":"to","type":"address"},{"name":"productId","type":"uint256"},{"name":"paymentId","type":"bytes32"}],"outputs":[{"name":"tokenId","type":"uint256"}]},
{"type":"function","name":"tokenOfPayment","stateMutability":"view","inputs":[{"name":"","type":"bytes32"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"productOf","stateMutability":"view","inputs":[{"name":"","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"event","name":"Minted","anonymous":false,"inputs":[{"name":"tokenId","type":"uint256","indexed":true},{"name":"paymentId","type":"bytes32","indexed":true},{"name":"to","type":"address","indexed":true},{"name":"productId","type":"uint256","indexed":false}]},
{"type":"error","name":"PaymentAlreadyMinted","inputs":[{"name":"paymentId","type":"bytes32"}]}]`
)

const (
	receiptPoll      = 100 * time.Millisecond
	gasLimitHeadroom = 120 // percent of the estimate
	gwei             = 1_000_000_000
	// stuckAlarm is how long the wallet may stay busy before the shop logs it at error level, once.
	stuckAlarm = 10 * time.Minute
)

var (
	tokenABI = mustABI(usdcABIJSON)
	nftABI   = mustABI(nftABIJSON)

	// What each of the token's custom errors means for the payment. Anything else is invalid_transaction_state.
	revertReasons = map[[4]byte]string{
		errorID(tokenABI, "InsufficientBalance"):      x402.CodeInsufficientFunds,
		errorID(tokenABI, "AuthorizationExpired"):     x402.CodeValidBefore,
		errorID(tokenABI, "AuthorizationNotYetValid"): x402.CodeValidAfter,
		errorID(tokenABI, "InvalidSignature"):         x402.CodeSignature,
		errorID(tokenABI, "InvalidRecipient"):         x402.CodeRecipient,
	}

	// The same for the require strings of Circle's FiatToken v2.2 (EIP3009, ECRecover and the ERC-20 transfer), which
	// reverts with Error(string), not custom errors. FiatToken v2.2 is the version deployed as USDC on Base Sepolia.
	revertStrings = map[string]string{
		"FiatTokenV2: authorization is not yet valid": x402.CodeValidAfter,
		"FiatTokenV2: authorization is expired":       x402.CodeValidBefore,
		"FiatTokenV2: invalid signature":              x402.CodeSignature,
		"ECRecover: invalid signature":                x402.CodeSignature,
		"ECRecover: invalid signature 's' value":      x402.CodeSignature,
		"ECRecover: invalid signature 'v' value":      x402.CodeSignature,
		"ECRecover: invalid signature length":         x402.CodeSignature,
		"ERC20: transfer amount exceeds balance":      x402.CodeInsufficientFunds,
	}
)

func mustABI(js string) abi.ABI {
	a, err := abi.JSON(strings.NewReader(js))
	if err != nil {
		panic(err)
	}
	return a
}

func errorID(a abi.ABI, name string) [4]byte {
	var id [4]byte
	h := a.Errors[name].ID
	copy(id[:], h[:4])
	return id
}

// EthChain is Chain over a go-ethereum RPC client. One shop wallet sends every transaction, one at a time: the
// sequencer keeps the nonce read, the signature, the send and the receipt wait together, so two payments never
// race for a nonce. A second shop process on the same wallet would only waste gas (ADR 0024).
type EthChain struct {
	client   *ethclient.Client
	key      *ecdsa.PrivateKey
	wallet   common.Address
	chainID  *big.Int
	token    common.Address
	nft      common.Address
	seq      chan struct{}
	logRange uint64
	// maxGasPrice is the gas price cap in wei.
	maxGasPrice *big.Int
	now         func() time.Time
	// busySince and busyLogged track a wallet that stays busy; gasLogged marks a gas price spike already logged.
	// The sequencer guards them. All three live in memory, so a restart starts every timer over.
	busySince  time.Time
	busyLogged bool
	gasLogged  bool
}

// ChainLimits are the node-facing limits of DialChain, named so the two numbers cannot be swapped at the call site.
type ChainLimits struct {
	// LogRange is the most blocks one eth_getLogs call may span; public nodes refuse wide ranges.
	LogRange uint64
	// MaxGasGwei is the highest gas price, in whole gwei, the wallet pays.
	MaxGasGwei uint64
}

// logLookback is how far back the reconciler looks for a payment's or a mint's log: about five and a half hours on
// Base Sepolia (ADR 0026).
const logLookback = 10_000

// DialChain connects to the chain at rpcURL. Errors never include the URL, which may carry an API key.
func DialChain(ctx context.Context, rpcURL string, key *ecdsa.PrivateKey, chainID int64, token, nft common.Address, limits ChainLimits) (*EthChain, error) {
	if limits.LogRange == 0 {
		return nil, errors.New("nftsale: log range must be at least 1")
	}
	if limits.MaxGasGwei == 0 {
		return nil, errors.New("nftsale: gas cap must be at least 1 gwei")
	}
	client, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return nil, errors.New("nftsale: chain RPC URL is not usable")
	}
	return &EthChain{
		client: client, key: key, wallet: crypto.PubkeyToAddress(key.PublicKey), chainID: big.NewInt(chainID),
		token: token, nft: nft, seq: make(chan struct{}, 1), logRange: limits.LogRange,
		maxGasPrice: new(big.Int).Mul(new(big.Int).SetUint64(limits.MaxGasGwei), big.NewInt(gwei)), now: time.Now,
	}, nil
}

// Close releases the RPC connection.
func (c *EthChain) Close() { c.client.Close() }

// scrub keeps a node's URL out of an error: ethclient and net/http errors carry it.
func scrub(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", op, err)
	}
	return fmt.Errorf("%s: chain RPC call failed", op)
}

func (c *EthChain) call(ctx context.Context, op string, to common.Address, data []byte) ([]byte, error) {
	out, err := c.client.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
	return out, scrub(op, err)
}

// AuthorizationUsed implements Chain.
func (c *EthChain) AuthorizationUsed(ctx context.Context, from common.Address, nonce [32]byte) (bool, error) {
	data, err := tokenABI.Pack("authorizationState", from, nonce)
	if err != nil {
		return false, err
	}
	out, err := c.call(ctx, "authorizationState", c.token, data)
	if err != nil {
		return false, err
	}
	vals, err := tokenABI.Unpack("authorizationState", out)
	if err != nil || len(vals) != 1 {
		return false, errors.New("authorizationState: unreadable answer")
	}
	used, _ := vals[0].(bool)
	return used, nil
}

// HeadTime implements Chain.
func (c *EthChain) HeadTime(ctx context.Context) (time.Time, error) {
	h, err := c.client.HeaderByNumber(ctx, nil)
	if err != nil {
		return time.Time{}, scrub("head", err)
	}
	return time.Unix(int64(h.Time), 0), nil //nolint:gosec // a block timestamp is far below 2^63
}

// WalletIdle implements Chain.
func (c *EthChain) WalletIdle(ctx context.Context) (bool, error) {
	pending, mined, err := c.nonces(ctx)
	return err == nil && pending == mined, err
}

// nonces reads the wallet's next nonce counting transactions in flight, and its next mined nonce.
func (c *EthChain) nonces(ctx context.Context) (pending, mined uint64, err error) {
	if pending, err = c.client.PendingNonceAt(ctx, c.wallet); err != nil {
		return 0, 0, scrub("pending nonce", err)
	}
	if mined, err = c.client.NonceAt(ctx, c.wallet, nil); err != nil {
		return 0, 0, scrub("nonce", err)
	}
	return pending, mined, nil
}

// logWindows splits the last lookback blocks up to head into windows of at most size blocks, newest first.
func logWindows(head, lookback, size uint64) [][2]uint64 {
	var floor uint64
	if head > lookback {
		floor = head - lookback
	}
	var out [][2]uint64
	for to := head; ; {
		from := floor
		if to-floor+1 > size {
			from = to - size + 1
		}
		out = append(out, [2]uint64{from, to})
		if from == floor {
			return out
		}
		to = from - 1
	}
}

// logTx returns the transaction of the newest log that matches the query, looking back logLookback blocks in
// windows the node accepts. A miss is an error the reconciler retries; it never fails a payment.
func (c *EthChain) logTx(ctx context.Context, op string, addr common.Address, topics [][]common.Hash) (common.Hash, error) {
	head, err := c.client.BlockNumber(ctx)
	if err != nil {
		return common.Hash{}, scrub(op, err)
	}
	for _, w := range logWindows(head, logLookback, c.logRange) {
		logs, err := c.client.FilterLogs(ctx, ethereum.FilterQuery{
			FromBlock: new(big.Int).SetUint64(w[0]), ToBlock: new(big.Int).SetUint64(w[1]), Addresses: []common.Address{addr}, Topics: topics,
		})
		if err != nil {
			return common.Hash{}, scrub(op, err)
		}
		if len(logs) > 0 {
			return logs[len(logs)-1].TxHash, nil
		}
	}
	return common.Hash{}, fmt.Errorf("%s: no matching log", op)
}

// AuthorizationTx implements Chain.
func (c *EthChain) AuthorizationTx(ctx context.Context, from common.Address, nonce [32]byte, to common.Address, value *big.Int) (common.Hash, bool, error) {
	tx, err := c.logTx(ctx, "AuthorizationUsed logs", c.token, [][]common.Hash{
		{tokenABI.Events["AuthorizationUsed"].ID}, {common.BytesToHash(from[:])}, {nonce},
	})
	if err != nil {
		return common.Hash{}, false, err
	}
	receipt, err := c.client.TransactionReceipt(ctx, tx)
	if err != nil {
		return common.Hash{}, false, scrub("authorization receipt", err)
	}
	transfer := tokenABI.Events["Transfer"].ID
	for _, l := range receipt.Logs {
		if l.Address == c.token && len(l.Topics) == 3 && l.Topics[0] == transfer && l.Topics[1] == common.BytesToHash(from[:]) &&
			l.Topics[2] == common.BytesToHash(to[:]) && new(big.Int).SetBytes(l.Data).Cmp(value) == 0 {
			return tx, true, nil
		}
	}
	return tx, false, nil
}

// MintedTx implements Chain.
func (c *EthChain) MintedTx(ctx context.Context, paymentID [32]byte) (common.Hash, error) {
	return c.logTx(ctx, "Minted logs", c.nft, [][]common.Hash{{nftABI.Events["Minted"].ID}, nil, {paymentID}})
}

func (c *EthChain) readUint(ctx context.Context, op string, a abi.ABI, method string, arg any) (*big.Int, error) {
	data, err := a.Pack(method, arg)
	if err != nil {
		return nil, err
	}
	out, err := c.call(ctx, op, c.nft, data)
	if err != nil {
		return nil, err
	}
	vals, err := a.Unpack(method, out)
	if err != nil || len(vals) != 1 {
		return nil, fmt.Errorf("%s: unreadable answer", op)
	}
	n, ok := vals[0].(*big.Int)
	if !ok {
		return nil, fmt.Errorf("%s: unreadable answer", op)
	}
	return n, nil
}

// TokenOfPayment implements Chain.
func (c *EthChain) TokenOfPayment(ctx context.Context, paymentID [32]byte) (*big.Int, error) {
	return c.readUint(ctx, "tokenOfPayment", nftABI, "tokenOfPayment", paymentID)
}

// ProductOf implements Chain.
func (c *EthChain) ProductOf(ctx context.Context, tokenID *big.Int) (*big.Int, error) {
	return c.readUint(ctx, "productOf", nftABI, "productOf", tokenID)
}

// Settle implements Chain.
func (c *EthChain) Settle(ctx context.Context, req SettleRequest) (common.Hash, error) {
	if len(req.Signature) != 65 {
		return common.Hash{}, &Revert{Reason: x402.CodeSignature}
	}
	var r, s [32]byte
	copy(r[:], req.Signature[:32])
	copy(s[:], req.Signature[32:64])
	data, err := tokenABI.Pack("transferWithAuthorization", req.From, req.To, req.Value, req.ValidAfter, req.ValidBefore, req.Nonce, req.Signature[64], r, s)
	if err != nil {
		return common.Hash{}, err
	}
	receipt, err := c.send(ctx, "transferWithAuthorization", c.token, data)
	if err != nil {
		return common.Hash{}, err
	}
	return receipt.TxHash, nil
}

// Mint implements Chain.
func (c *EthChain) Mint(ctx context.Context, to common.Address, productNumber uint64, paymentID [32]byte) (*big.Int, common.Hash, error) {
	data, err := nftABI.Pack("mint", to, new(big.Int).SetUint64(productNumber), paymentID)
	if err != nil {
		return nil, common.Hash{}, err
	}
	receipt, err := c.send(ctx, "mint", c.nft, data)
	if err != nil {
		return nil, common.Hash{}, err
	}
	minted := nftABI.Events["Minted"].ID
	for _, l := range receipt.Logs {
		if l.Address == c.nft && len(l.Topics) == 4 && l.Topics[0] == minted && l.Topics[2] == common.Hash(paymentID) {
			return l.Topics[1].Big(), receipt.TxHash, nil
		}
	}
	return nil, common.Hash{}, errors.New("mint: the receipt has no Minted log")
}

// lock takes the sequencer, or gives up when ctx ends; a bare mutex could not.
func (c *EthChain) lock(ctx context.Context) (unlock func(), err error) {
	select {
	case c.seq <- struct{}{}:
		return func() { <-c.seq }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// send signs and sends one transaction from the shop wallet and waits for its receipt. A wallet with a transaction
// still in flight sends nothing (ErrWalletBusy). The gas estimate is the simulation: a revert there is a *Revert and
// nothing is sent. A gas price above the cap sends nothing (ErrGasAboveCap). A receipt with status 0 is a *Revert too.
func (c *EthChain) send(ctx context.Context, op string, to common.Address, data []byte) (*types.Receipt, error) {
	unlock, err := c.lock(ctx)
	if err != nil {
		return nil, scrub(op, err)
	}
	defer unlock()
	nonce, mined, err := c.nonces(ctx)
	if err != nil {
		return nil, err
	}
	if nonce != mined {
		c.noteBusy(ctx, nonce, mined)
		return nil, ErrWalletBusy
	}
	c.busySince, c.busyLogged = time.Time{}, false
	msg := ethereum.CallMsg{From: c.wallet, To: &to, Data: data}
	gas, err := c.client.EstimateGas(ctx, msg)
	if err != nil {
		if rev := revertOf(err); rev != nil {
			return nil, rev
		}
		return nil, scrub(op, err)
	}
	price, err := c.client.SuggestGasPrice(ctx)
	if err != nil {
		return nil, scrub(op, err)
	}
	if price.Cmp(c.maxGasPrice) > 0 {
		c.noteGasAboveCap(ctx, price)
		return nil, ErrGasAboveCap
	}
	c.gasLogged = false
	tx, err := types.SignTx(types.NewTx(&types.LegacyTx{
		Nonce: nonce, GasPrice: price, Gas: gas * gasLimitHeadroom / 100, To: &to, Data: data,
	}), types.LatestSignerForChainID(c.chainID), c.key)
	if err != nil {
		return nil, fmt.Errorf("%s: sign: %w", op, err)
	}
	if err := c.client.SendTransaction(ctx, tx); err != nil {
		return nil, scrub(op, err)
	}
	receipt, err := c.waitReceipt(ctx, op, tx.Hash())
	if err != nil {
		return nil, err
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return nil, c.replay(ctx, msg, receipt)
	}
	return receipt, nil
}

// noteGasAboveCap logs the first cap hit of a spike at warn level; the payments waiting on it can outlast their
// authorization and expire, so the log is how a person learns why. The caller holds the sequencer.
func (c *EthChain) noteGasAboveCap(ctx context.Context, price *big.Int) {
	if c.gasLogged {
		return
	}
	c.gasLogged = true
	slog.WarnContext(ctx, "gas price above the cap: NFT sales wait for it to fall, and a long spike can let a payment expire",
		"gas_price_wei", price.String(), "cap_wei", c.maxGasPrice.String())
}

// noteBusy logs once at error level when the wallet has been busy for stuckAlarm: a transaction that never mines
// pauses every NFT sale until a person replaces it at its nonce. The timer is in memory: a restart starts it over.
// The caller holds the sequencer.
func (c *EthChain) noteBusy(ctx context.Context, pending, mined uint64) {
	now := c.now()
	if c.busySince.IsZero() {
		c.busySince = now
	}
	if !c.busyLogged && now.Sub(c.busySince) >= stuckAlarm {
		c.busyLogged = true
		slog.ErrorContext(ctx, "shop wallet transaction stuck: NFT sales wait until it is replaced by hand at its nonce",
			"wallet", c.wallet.Hex(), "mined_nonce", mined, "pending_nonce", pending, "busy_for", now.Sub(c.busySince).String())
	}
}

func (c *EthChain) waitReceipt(ctx context.Context, op string, hash common.Hash) (*types.Receipt, error) {
	for {
		receipt, err := c.client.TransactionReceipt(ctx, hash)
		if err == nil {
			return receipt, nil
		}
		if !errors.Is(err, ethereum.NotFound) && ctx.Err() == nil {
			return nil, scrub(op, err)
		}
		select {
		case <-ctx.Done():
			return nil, scrub(op, ctx.Err())
		case <-time.After(receiptPoll):
		}
	}
}

// replay asks for the reason a mined transaction failed by repeating it as a call on the block before.
func (c *EthChain) replay(ctx context.Context, msg ethereum.CallMsg, receipt *types.Receipt) error {
	if receipt.BlockNumber != nil && receipt.BlockNumber.Sign() > 0 {
		_, err := c.client.CallContract(ctx, msg, new(big.Int).Sub(receipt.BlockNumber, big.NewInt(1)))
		if rev := revertOf(err); rev != nil {
			return rev
		}
	}
	return &Revert{Reason: x402.CodeInvalidTransactionState}
}

// revertOf reads a node's answer to a simulated call. A revert carries data (a custom error's 4-byte selector, or
// Error(string) with its reason) or says so in its message; any other failure is not a revert, and nil is returned
// for it.
func revertOf(err error) *Revert {
	var de rpc.DataError
	if err == nil || !errors.As(err, &de) {
		return nil
	}
	var selector [4]byte
	data, _ := de.ErrorData().(string)
	raw, decodeErr := hexutil.Decode(data)
	if decodeErr != nil || len(raw) < 4 {
		if !strings.Contains(de.Error(), "revert") {
			return nil
		}
		return &Revert{Reason: x402.CodeInvalidTransactionState}
	}
	copy(selector[:], raw)
	if reason, ok := revertReasons[selector]; ok {
		return &Revert{Reason: reason}
	}
	if msg, err := abi.UnpackRevert(raw); err == nil {
		if reason, ok := revertStrings[msg]; ok {
			return &Revert{Reason: reason}
		}
	}
	return &Revert{Reason: x402.CodeInvalidTransactionState}
}
