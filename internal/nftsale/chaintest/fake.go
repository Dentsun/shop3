// Package chaintest is an in-memory chain for tests: it keeps the token's used authorizations and the NFT's minted
// payments, counts what was sent, and lets a test fail or block each step.
package chaintest

import (
	"context"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/nftsale"
)

type authKey struct {
	from  common.Address
	nonce [32]byte
}

// transfer is what the transaction that used an authorization moved.
type transfer struct {
	tx    common.Hash
	to    common.Address
	value int64
}

// Fake implements nftsale.Chain. Several services may share one Fake, as several processes share one chain.
type Fake struct {
	// OnSettle runs at the start of every Settle call, before it changes anything. Returning an error makes the call
	// fail with it; it may block (honouring ctx) or call MarkUsed to play a transaction that mined meanwhile.
	OnSettle func(ctx context.Context, call int, req nftsale.SettleRequest) error
	// OnMint is OnSettle for Mint.
	OnMint func(ctx context.Context, call int) error
	// SettleRevert, when set, makes every Settle revert with it and change nothing.
	SettleRevert *nftsale.Revert
	// ReadErr, when set, fails every read.
	ReadErr error
	// HeadClock is the head block's timestamp; nil means a chain whose head is at the epoch, so nothing has expired.
	HeadClock func() time.Time
	// WalletBusy makes WalletIdle report a transaction in flight.
	WalletBusy bool
	// OnWalletIdle runs at the start of every WalletIdle call; it may call MarkMinted to play a mint that mined meanwhile.
	OnWalletIdle func()

	mu           sync.Mutex
	used         map[authKey]transfer
	tokens       map[[32]byte]*big.Int
	mintTxs      map[[32]byte]common.Hash
	products     map[string]uint64
	owners       map[string]common.Address
	next         int64
	settles      int
	mints        int
	productReads int
	moved        int
}

// New returns an empty chain.
func New() *Fake {
	return &Fake{used: map[authKey]transfer{}, tokens: map[[32]byte]*big.Int{}, mintTxs: map[[32]byte]common.Hash{},
		products: map[string]uint64{}, owners: map[string]common.Address{}, next: 1}
}

func label(parts ...[]byte) common.Hash { return crypto.Keccak256Hash(parts...) }

// MarkUsed plays an authorization that was mined by a transaction the shop did not wait for; the transaction moved
// value from from to to, which may be somewhere other than the shop.
func (f *Fake) MarkUsed(from common.Address, nonce [32]byte, to common.Address, value int64) common.Hash {
	f.mu.Lock()
	defer f.mu.Unlock()
	tx := label([]byte("settle"), from[:], nonce[:])
	f.used[authKey{from, nonce}] = transfer{tx, to, value}
	f.moved++
	return tx
}

// MarkMinted plays a mint that happened without the shop learning of it, and returns its token ID.
func (f *Fake) MarkMinted(paymentID [32]byte, to common.Address, productNumber uint64) *big.Int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mintLocked(paymentID, to, productNumber)
}

func (f *Fake) mintLocked(paymentID [32]byte, to common.Address, productNumber uint64) *big.Int {
	token := big.NewInt(f.next)
	f.next++
	f.tokens[paymentID] = token
	f.products[token.String()] = productNumber
	f.owners[token.String()] = to
	f.mintTxs[paymentID] = label([]byte("mint"), paymentID[:])
	return token
}

// SettleCalls is the number of Settle calls, whatever their outcome.
func (f *Fake) SettleCalls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.settles }

// Transfers is the number of authorizations that moved money.
func (f *Fake) Transfers() int { f.mu.Lock(); defer f.mu.Unlock(); return f.moved }

// MintCalls is the number of Mint calls, whatever their outcome.
func (f *Fake) MintCalls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.mints }

// Tokens is the number of tokens minted.
func (f *Fake) Tokens() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.tokens) }

// OwnerOf is who a token was minted to.
func (f *Fake) OwnerOf(token string) common.Address {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[token]
}

// AuthorizationUsed implements nftsale.Chain.
func (f *Fake) AuthorizationUsed(_ context.Context, from common.Address, nonce [32]byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.used[authKey{from, nonce}]
	return ok, f.ReadErr
}

// AuthorizationTx implements nftsale.Chain.
func (f *Fake) AuthorizationTx(_ context.Context, from common.Address, nonce [32]byte, to common.Address, value *big.Int) (common.Hash, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.used[authKey{from, nonce}]
	return t.tx, t.to == to && value.IsInt64() && value.Int64() == t.value, f.ReadErr
}

// HeadTime implements nftsale.Chain.
func (f *Fake) HeadTime(context.Context) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.HeadClock == nil {
		return time.Unix(0, 0), f.ReadErr
	}
	return f.HeadClock(), f.ReadErr
}

// WalletIdle implements nftsale.Chain.
func (f *Fake) WalletIdle(context.Context) (bool, error) {
	f.mu.Lock()
	hook := f.OnWalletIdle
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.WalletBusy, f.ReadErr
}

// Settle implements nftsale.Chain.
func (f *Fake) Settle(ctx context.Context, req nftsale.SettleRequest) (common.Hash, error) {
	f.mu.Lock()
	f.settles++
	call, hook, revert := f.settles, f.OnSettle, f.SettleRevert
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, call, req); err != nil {
			return common.Hash{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return common.Hash{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := authKey{req.From, req.Nonce}
	if _, ok := f.used[key]; ok {
		return common.Hash{}, &nftsale.Revert{Reason: "invalid_transaction_state"} // AuthorizationAlreadyUsed
	}
	if revert != nil {
		return common.Hash{}, revert
	}
	tx := label([]byte("settle"), req.From[:], req.Nonce[:])
	f.used[key] = transfer{tx, req.To, req.Value.Int64()}
	f.moved++
	return tx, nil
}

// TokenOfPayment implements nftsale.Chain.
func (f *Fake) TokenOfPayment(_ context.Context, paymentID [32]byte) (*big.Int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tokens[paymentID]; ok {
		return new(big.Int).Set(t), f.ReadErr
	}
	return new(big.Int), f.ReadErr
}

// MintedTx implements nftsale.Chain.
func (f *Fake) MintedTx(_ context.Context, paymentID [32]byte) (common.Hash, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mintTxs[paymentID], f.ReadErr
}

// Mint implements nftsale.Chain.
func (f *Fake) Mint(ctx context.Context, to common.Address, productNumber uint64, paymentID [32]byte) (*big.Int, common.Hash, error) {
	f.mu.Lock()
	f.mints++
	call, hook := f.mints, f.OnMint
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, call); err != nil {
			return nil, common.Hash{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, common.Hash{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tokens[paymentID]; ok {
		return nil, common.Hash{}, &nftsale.Revert{Reason: "invalid_transaction_state"} // PaymentAlreadyMinted
	}
	token := f.mintLocked(paymentID, to, productNumber)
	return token, f.mintTxs[paymentID], nil
}

// ProductOf implements nftsale.Chain.
func (f *Fake) ProductOf(_ context.Context, tokenID *big.Int) (*big.Int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.productReads++
	return new(big.Int).SetUint64(f.products[tokenID.String()]), f.ReadErr
}

// ProductOfCalls is the number of ProductOf calls, whatever their outcome.
func (f *Fake) ProductOfCalls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.productReads }

var _ nftsale.Chain = (*Fake)(nil)
