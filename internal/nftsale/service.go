// Package nftsale sells an NFT for a verified x402 payment: it records the payment with its order, settles the
// payment on the chain, mints the token and finishes whatever a crash left half done (ADR 0024).
package nftsale

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/ids"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/x402"
)

const (
	// DefaultSettleBudget is how long a request waits for the sale to finish before it answers 202.
	DefaultSettleBudget = 20 * time.Second
	// settleMargin is the time a payment must still have before validBefore for the shop to submit it: the chain's
	// clock can run ahead of the shop's, and a transaction takes a moment to mine.
	settleMargin = 15 * time.Second
	pollEvery    = 100 * time.Millisecond
	// reconcileUnit bounds one payment's work in the reconciler.
	reconcileUnit = 30 * time.Second
	// mintAttemptCap is the number of counted failed mints that ends a payment mint_failed, the card cap of ADR 0030.
	mintAttemptCap = 10
	// A payment whose reconciler unit failed waits backoffFirst before the next try, doubling up to backoffMax.
	backoffFirst = 5 * time.Second
	backoffMax   = 5 * time.Minute

	statusPending    = "pending"
	statusSettled    = "settled"
	statusDelivered  = "delivered"
	statusFailed     = "failed"
	statusMintFailed = "mint_failed"

	// limitLockKey serializes the mint-limit count and the insert across every shop process on the database.
	limitLockKey int64 = 0x6e66746c696d
)

var (
	// ErrPaymentUsed means the signed payment already bought something else: another product or another address.
	ErrPaymentUsed = errors.New("payment already used for another purchase")
	// ErrNotFound means no payment was recorded for the (payer, nonce).
	ErrNotFound = errors.New("payment not found")
	// ErrSoldOut means a mint limit for the UTC day is reached; nothing was recorded.
	ErrSoldOut = errors.New("sold out for today")

	// errWaiting means the payment cannot move yet and nothing was changed; the next pass asks the chain again.
	errWaiting = errors.New("payment is waiting on the chain")
	// errNotSettled means a conditional update found the payment in another status.
	errNotSettled = errors.New("payment is not settled")

	productSlug = regexp.MustCompile(`^cat-([0-9]{2})$`)
)

// Config is what the service takes from the shop's settings.
type Config struct {
	// PublicURL starts every order permalink and token image. No trailing slash.
	PublicURL string
	// PayTo is the shop wallet the authorizations pay; it signs the transactions too.
	PayTo common.Address
	// SettleBudget is the request's wait for the sale; zero means DefaultSettleBudget. Tests shorten it.
	SettleBudget time.Duration
	// LimitPerPayer and LimitPerDay cap the sales one payer, and all payers, may make each UTC day (ADR 0045).
	// Zero means no cap.
	LimitPerPayer int
	LimitPerDay   int
}

// Service runs NFT sales.
type Service struct {
	pool     *pgxpool.Pool
	clock    clock.Clock
	chain    Chain
	products Catalog
	cfg      Config

	mu       sync.Mutex
	inflight map[string]struct{} // payments this process is advancing
	backoff  map[string]retry    // open payments the reconciler skips until their retry time

	tokensMu sync.Mutex
	tokens   map[string]uint64 // token ID to product number, for tokens the chain has answered for
}

// retry is when the reconciler may next try a payment, and the wait that led there.
type retry struct {
	at   time.Time
	wait time.Duration
}

// Catalog is the product lookup the metadata route needs; *catalog.Store satisfies it.
type Catalog interface {
	Get(ctx context.Context, id string) (catalog.Product, error)
}

// NewService returns a Service on pool and chain.
func NewService(pool *pgxpool.Pool, clk clock.Clock, chain Chain, products Catalog, cfg Config) *Service {
	if cfg.SettleBudget <= 0 {
		cfg.SettleBudget = DefaultSettleBudget
	}
	return &Service{pool: pool, clock: clk, chain: chain, products: products, cfg: cfg, inflight: map[string]struct{}{}, backoff: map[string]retry{}, tokens: map[string]uint64{}}
}

// State is how far a sale has got.
type State string

// The states a Result can report.
const (
	// Delivered: the payment settled and the token is minted.
	Delivered State = "delivered"
	// InProgress: the sale is not finished; the reconciler will finish it.
	InProgress State = "in_progress"
	// Failed: settlement was refused before any money moved; Reason says why.
	Failed State = "failed"
	// MintFailed: the payment settled but its mint failed too often; the money is kept and a person must act.
	MintFailed State = "mint_failed"
)

// Result is a sale as stored. Every field comes from the database rows, so the answer to a repeat is the answer to
// the first request.
type Result struct {
	State     State
	OrderID   string
	PaymentID string
	// Status is the payment's status: pending, settled, delivered, failed or mint_failed.
	Status       string
	Payer        string
	ProductID    string
	DeliverTo    string
	TokenID      string // decimal; set when Delivered
	SettleTx     string // set once settled
	MintTx       string // set when Delivered
	Reason       string // x402 error code; set when Failed
	PermalinkURL string
}

// Input is a verified payment and what it buys. DeliverTo is the resolved, lower-case address.
type Input struct {
	Payment   x402.Verified
	ProductID string
	Name      string
	Image     string // the picture path, copied into the order line
	Price     int64
	DeliverTo string
}

// Purchase records the payment with its order, then drives the sale until it is delivered, failed, mint_failed or the
// budget ends. A payment that was recorded before is answered from its row: ErrPaymentUsed for another product or
// address, otherwise the stored sale. The work runs on a context the client cannot cancel, so a client that hangs up
// never abandons half a payment. No transaction or pooled connection is held across a chain call or a poll.
func (s *Service) Purchase(ctx context.Context, in Input) (Result, error) {
	ctx, cancel := s.budget(ctx)
	defer cancel()
	id, created, err := s.record(ctx, in)
	if err != nil {
		return Result{}, err
	}
	if !created {
		return s.repeat(ctx, in)
	}
	return s.drive(ctx, id)
}

// Repeat answers a payment that was recorded before without recording anything. ErrNotFound means it was not.
func (s *Service) Repeat(ctx context.Context, in Input) (Result, error) {
	ctx, cancel := s.budget(ctx)
	defer cancel()
	return s.repeat(ctx, in)
}

func (s *Service) budget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.cfg.SettleBudget)
}

func (s *Service) repeat(ctx context.Context, in Input) (Result, error) {
	p, err := db.New(s.pool).GetX402PaymentByPayerNonce(ctx, db.GetX402PaymentByPayerNonceParams{Payer: &in.Payment.Payer, Nonce: &in.Payment.Nonce})
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, fmt.Errorf("read payment: %w", err)
	}
	if deref(p.ProductID) != in.ProductID || deref(p.DeliverTo) != in.DeliverTo {
		return Result{}, ErrPaymentUsed
	}
	return s.drive(ctx, p.ID)
}

// record is the single point where a payment is accepted: the payment and its order commit together, or the
// (payer, nonce) was recorded before and nothing is written.
func (s *Service) record(ctx context.Context, in Input) (id string, created bool, err error) {
	id, err = ids.New("pay_")
	if err != nil {
		return "", false, err
	}
	orderID, err := ids.New("ord_")
	if err != nil {
		return "", false, err
	}
	items, err := json.Marshal([]orders.NFTItem{{ProductID: in.ProductID, Name: in.Name, Image: in.Image, Quantity: 1, UnitAmountBase: in.Price}})
	if err != nil {
		return "", false, err
	}
	now := s.clock.Now()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("record x402 payment: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	v := in.Payment
	if s.cfg.LimitPerPayer > 0 || s.cfg.LimitPerDay > 0 {
		repeat, err := s.checkLimits(ctx, tx, q, v.Payer, v.Nonce, now)
		if err != nil || repeat {
			return "", false, err
		}
	}
	n, err := q.InsertX402Payment(ctx, db.InsertX402PaymentParams{
		ID: id, IdempotencyKey: "x402:" + v.Payer + ":" + v.Nonce, Payer: &v.Payer, Nonce: &v.Nonce, ProductID: &in.ProductID,
		DeliverTo: &in.DeliverTo, AmountBase: &v.Value, ValidAfter: &v.ValidAfter, ValidBefore: &v.ValidBefore, Signature: &v.Signature, Now: now,
	})
	if err != nil {
		return "", false, fmt.Errorf("record x402 payment: %w", err)
	}
	if n == 0 {
		return "", false, nil
	}
	if err := q.InsertNFTOrder(ctx, db.InsertNFTOrderParams{ID: orderID, Items: items, TotalBase: &in.Price, DeliverTo: &in.DeliverTo, Now: now}); err != nil {
		return "", false, fmt.Errorf("insert NFT order: %w", err)
	}
	if err := q.SetPaymentOrder(ctx, db.SetPaymentOrderParams{ID: id, OrderID: &orderID}); err != nil {
		return "", false, fmt.Errorf("link payment to order: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("record x402 payment: %w", err)
	}
	return id, true, nil
}

// checkLimits takes the limit lock for the rest of tx, then reports a repeat of a recorded payment, which is never
// refused, or ErrSoldOut when the payer or the day is at its cap. A count under the lock, not a counter, so a payment
// that fails frees its slot and no extra state can drift from the payments (ADR 0045).
func (s *Service) checkLimits(ctx context.Context, tx pgx.Tx, q *db.Queries, payer, nonce string, now time.Time) (repeat bool, err error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, limitLockKey); err != nil {
		return false, fmt.Errorf("lock mint limits: %w", err)
	}
	_, err = q.GetX402PaymentByPayerNonce(ctx, db.GetX402PaymentByPayerNonceParams{Payer: &payer, Nonce: &nonce})
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read payment: %w", err)
	}
	c, err := q.CountX402PaymentsSince(ctx, db.CountX402PaymentsSinceParams{Payer: payer, Since: DayStart(now)})
	if err != nil {
		return false, fmt.Errorf("count today's payments: %w", err)
	}
	if atCap(c.ByPayer, s.cfg.LimitPerPayer) || atCap(c.Total, s.cfg.LimitPerDay) {
		return false, ErrSoldOut
	}
	return false, nil
}

// SoldOut reports whether today's sales in total are at the cap. It takes no lock, so it is a hint for the offer;
// record has the final say.
func (s *Service) SoldOut(ctx context.Context) (bool, error) {
	if s.cfg.LimitPerDay <= 0 {
		return false, nil
	}
	c, err := db.New(s.pool).CountX402PaymentsSince(ctx, db.CountX402PaymentsSinceParams{Since: DayStart(s.clock.Now())})
	if err != nil {
		return false, fmt.Errorf("count today's payments: %w", err)
	}
	return atCap(c.Total, s.cfg.LimitPerDay), nil
}

func atCap(count int64, limit int) bool { return limit > 0 && count >= int64(limit) }

// DayStart is the UTC midnight that starts now's day, when the mint limits reset.
func DayStart(now time.Time) time.Time { return now.UTC().Truncate(24 * time.Hour) }

// drive advances the payment until it is final or ctx ends. A request that cannot claim the payment (another
// goroutine, such as the reconciler, has it) polls the row like a duplicate.
func (s *Service) drive(ctx context.Context, id string) (Result, error) {
	for {
		p, err := db.New(s.pool).GetPayment(ctx, id)
		if err != nil && ctx.Err() == nil {
			return Result{}, fmt.Errorf("read payment: %w", err)
		}
		if ctx.Err() != nil || p.Status == statusDelivered || p.Status == statusFailed || p.Status == statusMintFailed {
			return s.result(id)
		}
		progressed := false
		if s.claim(id) {
			err := s.advance(ctx, id)
			s.release(id)
			if err != nil && ctx.Err() == nil && !errors.Is(err, errWaiting) {
				slog.WarnContext(ctx, "advance left an NFT payment open", "payment_id", id, "error", err)
			}
			progressed = err == nil
		}
		if !progressed {
			select {
			case <-ctx.Done():
			case <-time.After(pollEvery):
			}
		}
	}
}

// result reads the sale back from the database on a context of its own, because the caller's budget may be spent.
func (s *Service) result(paymentID string) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q := db.New(s.pool)
	p, err := q.GetPayment(ctx, paymentID)
	if err != nil {
		return Result{}, fmt.Errorf("read payment: %w", err)
	}
	r := Result{
		PaymentID: p.ID, Status: p.Status, Payer: deref(p.Payer), ProductID: deref(p.ProductID),
		DeliverTo: deref(p.DeliverTo), SettleTx: deref(p.SettleTx), MintTx: deref(p.MintTx), Reason: deref(p.ResponseCode),
		State: InProgress,
	}
	// A payment from the interim step (ADR 0017) that migration 00006 failed has no order.
	if p.OrderID != nil {
		o, err := q.GetOrder(ctx, *p.OrderID)
		if err != nil {
			return Result{}, fmt.Errorf("read order: %w", err)
		}
		r.OrderID, r.PermalinkURL = o.ID, s.cfg.PublicURL+"/v1/orders/"+o.ID
		if o.TokenID != nil {
			r.TokenID = strconv.FormatInt(*o.TokenID, 10)
		}
	}
	switch p.Status {
	case statusDelivered:
		r.State = Delivered
	case statusFailed:
		r.State = Failed
	case statusMintFailed:
		r.State = MintFailed
	}
	return r, nil
}

func (s *Service) claim(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.inflight[id]; busy {
		return false
	}
	s.inflight[id] = struct{}{}
	return true
}

func (s *Service) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, id)
}

// due reports whether the reconciler may try id now, that is, not inside a backoff a failed unit started.
func (s *Service) due(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.clock.Now().Before(s.backoff[id].at)
}

// noteUnit records a reconciler unit's outcome: a failure starts or doubles the payment's backoff, a success ends it,
// and a wait on the chain leaves it as it was. The request path never consults it.
func (s *Service) noteUnit(id string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		delete(s.backoff, id)
	case !errors.Is(err, errWaiting):
		wait := min(max(2*s.backoff[id].wait, backoffFirst), backoffMax)
		s.backoff[id] = retry{at: s.clock.Now().Add(wait), wait: wait}
	}
}

// keepBackoff drops the backoff of every payment that is no longer open, such as one a request finished.
func (s *Service) keepBackoff(open []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make(map[string]retry, len(s.backoff))
	for _, id := range open {
		if r, ok := s.backoff[id]; ok {
			kept[id] = r
		}
	}
	s.backoff = kept
}

// advance takes a payment as far as it can go: settle if pending, then mint if settled. It is the one step function
// the request and the reconciler share. The chain is the lock: authorizationState and tokenOfPayment say what already
// happened, so a repeat after a crash or from two processes does nothing twice. The caller holds the in-process
// claim. An unknown outcome (the RPC failed) leaves the row as it was and returns the error; errWaiting says the row
// must wait.
func (s *Service) advance(ctx context.Context, id string) error {
	p, err := db.New(s.pool).GetPayment(ctx, id)
	if err != nil {
		return fmt.Errorf("read payment: %w", err)
	}
	if p.Status == statusPending {
		if err := s.settle(ctx, p); err != nil {
			return err
		}
		if p, err = db.New(s.pool).GetPayment(ctx, id); err != nil {
			return fmt.Errorf("read payment: %w", err)
		}
	}
	if p.Status == statusSettled {
		return s.deliver(ctx, p)
	}
	return nil
}

func (s *Service) settle(ctx context.Context, p db.Payment) error {
	from, nonce, err := authorizationOf(p)
	if err != nil {
		return err
	}
	used, err := s.chain.AuthorizationUsed(ctx, from, nonce)
	if err != nil {
		return err
	}
	if used {
		return s.settledByAuthorization(ctx, p, from, nonce)
	}
	validBefore, ok := new(big.Int).SetString(deref(p.ValidBefore), 10)
	if !ok {
		return fmt.Errorf("payment %s has no usable validBefore", p.ID)
	}
	if validBefore.IsInt64() && s.clock.Now().Add(settleMargin).Unix() >= validBefore.Int64() {
		return s.expire(ctx, p, from, nonce, validBefore.Int64())
	}
	req, err := settleRequest(p, from, nonce, s.cfg.PayTo)
	if err != nil {
		return err
	}
	tx, err := s.chain.Settle(ctx, req)
	var rev *Revert
	if errors.As(err, &rev) {
		if rev.Reason == x402.CodeValidAfter {
			return errWaiting // the chain's clock lags the shop's; the authorization will be valid shortly
		}
		// A second submission can revert because the first one mined: only an authorization still unused after the
		// revert, with no transaction of ours still in flight, is a definite failure.
		used, uerr := s.chain.AuthorizationUsed(ctx, from, nonce)
		if uerr != nil {
			return uerr
		}
		if used {
			return s.settledByAuthorization(ctx, p, from, nonce)
		}
		idle, ierr := s.chain.WalletIdle(ctx)
		if ierr != nil {
			return ierr
		}
		if !idle {
			return errWaiting
		}
		return s.fail(ctx, p, rev.Reason)
	}
	if err != nil {
		return err
	}
	return s.markSettled(ctx, p.ID, tx)
}

// expire runs when the payment is too close to validBefore to submit. It fails the payment only once the chain's own
// head is at or past validBefore and the authorization is still unused, because a transaction the shop sent earlier
// may yet mine before then; until that, the row waits unchanged. (A local chain that mines only on demand keeps an old
// head, so expiry there waits for the next block.)
func (s *Service) expire(ctx context.Context, p db.Payment, from common.Address, nonce [32]byte, validBefore int64) error {
	head, err := s.chain.HeadTime(ctx)
	if err != nil {
		return err
	}
	if head.Unix() < validBefore {
		return errWaiting
	}
	used, err := s.chain.AuthorizationUsed(ctx, from, nonce)
	if err != nil {
		return err
	}
	if used {
		return s.settledByAuthorization(ctx, p, from, nonce)
	}
	return s.fail(ctx, p, x402.CodeValidBefore)
}

func (s *Service) settledByAuthorization(ctx context.Context, p db.Payment, from common.Address, nonce [32]byte) error {
	if p.AmountBase == nil {
		return fmt.Errorf("payment %s has no amount", p.ID)
	}
	tx, paid, err := s.chain.AuthorizationTx(ctx, from, nonce, s.cfg.PayTo, big.NewInt(*p.AmountBase))
	if err != nil {
		return err
	}
	if !paid {
		return s.fail(ctx, p, x402.CodeInvalidTransactionState) // the nonce was spent on a transfer that did not pay the shop
	}
	return s.markSettled(ctx, p.ID, tx)
}

func (s *Service) markSettled(ctx context.Context, id string, tx common.Hash) error {
	hash := tx.Hex()
	n, err := db.New(s.pool).SettleX402Payment(ctx, db.SettleX402PaymentParams{ID: id, SettleTx: &hash, Now: s.clock.Now()})
	if err != nil {
		return fmt.Errorf("mark payment settled: %w", err)
	}
	if n == 0 {
		p, err := db.New(s.pool).GetPayment(ctx, id)
		if err != nil {
			return fmt.Errorf("read payment: %w", err)
		}
		if p.Status == statusFailed {
			slog.ErrorContext(ctx, "NFT payment settled on the chain but is recorded as failed", "payment_id", id, "settle_tx", hash)
			return fmt.Errorf("payment %s settled on the chain but is recorded as failed", id)
		}
	}
	return nil
}

// fail ends a payment that was refused before any money moved: the payment is failed, its signature dropped and its
// order canceled, together.
func (s *Service) fail(ctx context.Context, p db.Payment, reason string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		now := s.clock.Now()
		n, err := q.FailX402Payment(ctx, db.FailX402PaymentParams{ID: p.ID, ResponseCode: &reason, Now: now})
		if err != nil {
			return fmt.Errorf("mark payment failed: %w", err)
		}
		if n == 0 {
			return nil // another process moved the payment on; its order is not ours to cancel
		}
		n, err = q.CancelNFTOrder(ctx, db.CancelNFTOrderParams{ID: deref(p.OrderID), Now: now})
		if err != nil {
			return fmt.Errorf("cancel order: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("order %s of failed payment %s is not paid", deref(p.OrderID), p.ID) // rolls the payment back
		}
		return nil
	})
}

func (s *Service) deliver(ctx context.Context, p db.Payment) error {
	paymentID, err := chainPaymentID(p.ID)
	if err != nil {
		return err
	}
	token, err := s.chain.TokenOfPayment(ctx, paymentID)
	if err != nil {
		return err
	}
	var mintTx common.Hash
	if token.Sign() == 0 {
		number, err := productNumber(deref(p.ProductID))
		if err != nil {
			return err
		}
		var mintedToken *big.Int
		mintedToken, mintTx, err = s.chain.Mint(ctx, common.HexToAddress(deref(p.DeliverTo)), number, paymentID)
		if err != nil {
			// A revert or a lost answer may hide a mint that did happen: the contract is the record.
			token, rerr := s.chain.TokenOfPayment(ctx, paymentID)
			if rerr != nil {
				return err
			}
			if token.Sign() == 0 {
				return s.countFailedMint(ctx, p, paymentID, err)
			}
			if mintTx, err = s.chain.MintedTx(ctx, paymentID); err != nil {
				return err
			}
			return s.markDelivered(ctx, p, token, mintTx)
		}
		token = mintedToken
	} else if mintTx, err = s.chain.MintedTx(ctx, paymentID); err != nil {
		return err
	}
	return s.markDelivered(ctx, p, token, mintTx)
}

// countFailedMint counts a failed mint, but only one known not to have happened: not a wait, not one cut short by the
// deadline, and none while a transaction of ours is still in flight. The attempt that reaches the cap ends the payment
// mint_failed; it settled, so it is never failed.
func (s *Service) countFailedMint(ctx context.Context, p db.Payment, paymentID [32]byte, mintErr error) error {
	if errors.Is(mintErr, errWaiting) || ctx.Err() != nil {
		return mintErr
	}
	idle, err := s.chain.WalletIdle(ctx)
	if err != nil || !idle {
		return mintErr
	}
	// A mint still pending at the first read may have mined since; only once the wallet is idle is a zero read final.
	token, err := s.chain.TokenOfPayment(ctx, paymentID)
	if err != nil || token.Sign() != 0 {
		return mintErr
	}
	counted, err := db.New(s.pool).CountFailedMint(ctx, db.CountFailedMintParams{ID: p.ID, Cap: mintAttemptCap, Now: s.clock.Now()})
	if errors.Is(err, pgx.ErrNoRows) {
		return mintErr // another process moved the payment on
	}
	if err != nil {
		return fmt.Errorf("count failed mint: %w", err)
	}
	if counted.Status != statusMintFailed {
		return mintErr
	}
	slog.ErrorContext(ctx, "NFT payment settled but its mint failed too often; a person must mint it by hand",
		"payment_id", p.ID, "attempts", counted.MintAttempts, "error", mintErr)
	return nil
}

func (s *Service) markDelivered(ctx context.Context, p db.Payment, token *big.Int, mintTx common.Hash) error {
	if !token.IsInt64() {
		return fmt.Errorf("token ID of payment %s does not fit an int64", p.ID)
	}
	id := token.Int64()
	hash := mintTx.Hex()
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		now := s.clock.Now()
		n, err := q.DeliverX402Payment(ctx, db.DeliverX402PaymentParams{ID: p.ID, MintTx: &hash, Now: now})
		if err != nil {
			return fmt.Errorf("mark payment delivered: %w", err)
		}
		if n == 0 {
			return errNotSettled
		}
		n, err = q.DeliverNFTOrder(ctx, db.DeliverNFTOrderParams{ID: deref(p.OrderID), TokenID: &id, Now: now})
		if err != nil {
			return fmt.Errorf("mark order delivered: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("order %s of payment %s is not paid", deref(p.OrderID), p.ID)
		}
		return nil
	})
	if !errors.Is(err, errNotSettled) {
		return err
	}
	// The payment was no longer settled: fine only if another process delivered it (both rows move together).
	cur, rerr := db.New(s.pool).GetPayment(ctx, p.ID)
	if rerr != nil {
		return fmt.Errorf("read payment: %w", rerr)
	}
	if cur.Status != statusDelivered {
		return fmt.Errorf("payment %s is %s, not settled, so it was not delivered", p.ID, cur.Status)
	}
	return nil
}

// Reconcile finishes every x402 payment that is pending or settled: settle it, expire it, or mint for it. A
// mint_failed payment is final and not listed. A failed unit never stops the others; the errors come back together.
func (s *Service) Reconcile(ctx context.Context) error {
	ids, err := db.New(s.pool).ListOpenX402Payments(ctx)
	if err != nil {
		return fmt.Errorf("list open x402 payments: %w", err)
	}
	s.keepBackoff(ids)
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		if !s.due(id) || !s.claim(id) {
			continue
		}
		unit, cancel := context.WithTimeout(ctx, reconcileUnit)
		err := s.advance(unit, id)
		cancel()
		s.release(id)
		s.noteUnit(id, err)
		if err != nil && !errors.Is(err, errWaiting) {
			errs = append(errs, fmt.Errorf("payment %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// Run reconciles at once and then every interval, until ctx ends. The caller waits for it to return before it
// closes the pool.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "NFT reconcile failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func authorizationOf(p db.Payment) (common.Address, [32]byte, error) {
	var nonce [32]byte
	raw, err := hex.DecodeString(strings.TrimPrefix(deref(p.Nonce), "0x"))
	if err != nil || len(raw) != 32 || !common.IsHexAddress(deref(p.Payer)) {
		return common.Address{}, nonce, fmt.Errorf("payment %s has no usable payer or nonce", p.ID)
	}
	copy(nonce[:], raw)
	return common.HexToAddress(deref(p.Payer)), nonce, nil
}

func settleRequest(p db.Payment, from common.Address, nonce [32]byte, to common.Address) (SettleRequest, error) {
	sig, err := hex.DecodeString(strings.TrimPrefix(deref(p.Signature), "0x"))
	after, ok1 := new(big.Int).SetString(deref(p.ValidAfter), 10)
	before, ok2 := new(big.Int).SetString(deref(p.ValidBefore), 10)
	if err != nil || len(sig) != 65 || !ok1 || !ok2 || p.AmountBase == nil {
		return SettleRequest{}, fmt.Errorf("payment %s has no usable authorization", p.ID)
	}
	return SettleRequest{
		Authorization: x402.Authorization{
			From: from, To: to, Value: big.NewInt(*p.AmountBase), ValidAfter: after, ValidBefore: before, Nonce: nonce,
		},
		Signature: sig,
	}, nil
}

// chainPaymentID is the payment's UUID bytes, left-padded to the 32 bytes the contract keys on.
func chainPaymentID(id string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(strings.TrimPrefix(id, "pay_"))
	if err != nil || len(raw) != 16 {
		return out, fmt.Errorf("payment ID %q is not a pay_ UUID", id)
	}
	copy(out[16:], raw)
	return out, nil
}

// productNumber is NN of the catalog slug cat-NN, the productId ShopNFT records (ADR 0016).
func productNumber(slug string) (uint64, error) {
	m := productSlug.FindStringSubmatch(slug)
	if m == nil {
		return 0, fmt.Errorf("product %q is not a cat-NN slug", slug)
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	return n, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
