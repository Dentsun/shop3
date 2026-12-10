// Package orders turns a paid checkout session into an order and ships it. It owns the card payment step: the
// authorization under the session's row lock, the intent row written before the acquirer is called, and the
// reconciler that finishes whatever a crash left open.
package orders

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/ids"
)

const (
	acquirerTimeout = 10 * time.Second
	gateWait        = 5 * time.Second // a payment request's wait for a gate slot (ADR 0048)
	currency        = "USD"           // the acquirer takes ISO 4217 in capitals
	kindGoods       = "goods"
	kindNFT         = "nft"

	statusPaid          = "paid"
	statusShipped       = "shipped"
	statusSettled       = "settled"
	statusRefunding     = "refunding"
	statusRefunded      = "refunded"
	statusCaptureFailed = "capture_failed"
	statusRefundFailed  = "refund_failed"

	// maxAcquirerFailures is how many failed reconciler attempts a capture or refund step gets (ADR 0030).
	maxAcquirerFailures = 10

	// A payout poll looks at windows of the contract's 31 days, and at most this many of them (ADR 0051).
	payoutWindowDays = 31
	maxPayoutWindows = 4

	paymentPending  = "pending"
	paymentApproved = "approved"
	paymentDeclined = "declined"
	paymentRejected = "rejected"
	paymentReversed = "reversed"
)

var (
	// ErrNotFound means no order has the ID. A malformed ID is the same error.
	ErrNotFound = errors.New("order not found")
	// ErrWrongState means the order's status does not allow the step asked for.
	ErrWrongState = errors.New("order is not in a state for this step")
	// ErrAcquirerUnavailable means the acquirer gave no answer; nothing was changed, so the call can be repeated.
	ErrAcquirerUnavailable = errors.New("acquirer unavailable")
	// ErrBusy means the shop ran out of room for the payment (a gate slot or a database connection) before it
	// changed anything, so the call can be repeated (ADR 0048).
	ErrBusy = errors.New("shop busy")

	orderIDPattern = regexp.MustCompile(`^ord_[0-9a-f]{32}$`)
	txHashPattern  = regexp.MustCompile(`^0x[0-9a-f]{64}$`) // the contract's tx_hash, and the orders table's payout_tx check
)

// ValidOrderID reports whether id has the shape of an order ID.
func ValidOrderID(id string) bool { return orderIDPattern.MatchString(id) }

// Config is what the service takes from the shop's settings.
type Config struct {
	// PublicURL starts every order permalink. No trailing slash.
	PublicURL string
	// ShipDelay is how long a paid goods order waits before the reconciler ships it.
	ShipDelay time.Duration
	// FingerprintSecret keys the fingerprint of a payment request; the shop passes its acquirer API key.
	FingerprintSecret string
}

// Service runs payments and orders.
type Service struct {
	pool     *pgxpool.Pool
	clock    clock.Clock
	sessions *checkout.Service
	acq      acquirer.Acquirer
	gate     *Gate
	cfg      Config
	fpKey    []byte

	noPayoutRoute sync.Once // logs once that the acquirer has no payout route
}

// NewService returns a Service. Its gate lets in half the pool's connections' worth of payment units.
func NewService(pool *pgxpool.Pool, clk clock.Clock, sessions *checkout.Service, acq acquirer.Acquirer, cfg Config) *Service {
	derived := hmac.New(sha256.New, []byte(cfg.FingerprintSecret))
	derived.Write([]byte("shop3 payment request fingerprint v1"))
	return &Service{
		pool: pool, clock: clk, sessions: sessions, acq: acq, cfg: cfg, fpKey: derived.Sum(nil),
		gate: newGate(gateSize(pool.Config().MaxConns)),
	}
}

// Admit takes a slot at the gate and returns its release. Call it before opening the transaction that Complete or
// Ship runs on, and release after that transaction ends: a unit holds a connection and then waits on the
// acquirer, which may need another.
func (s *Service) Admit(ctx context.Context) (release func(), err error) { return s.gate.Acquire(ctx) }

// Fingerprint identifies a payment request for the idempotency store. A payment token is a credential, so it is
// keyed (HMAC-SHA256), never hashed bare (ADR 0021).
func (s *Service) Fingerprint(handlerID, token string) []byte {
	m := hmac.New(sha256.New, s.fpKey)
	m.Write([]byte(handlerID))
	m.Write([]byte{0})
	m.Write([]byte(token))
	return m.Sum(nil)
}

// Permalink is the public address of an order.
func (s *Service) Permalink(orderID string) string { return s.cfg.PublicURL + "/v1/orders/" + orderID }

// Order is an order as stored. Items are copied from the session when the card is approved.
type Order struct {
	ID                string
	Kind              string
	CheckoutSessionID string
	Items             []checkout.Item
	TotalMinor        int64
	Status            string
	LifecycleID       string
	ApprovalCode      string
	CaptureID         string
	CreatedAt         time.Time
	ShippedAt         *time.Time
	// NFT is set for an NFT order, which has no session, no minor-unit total and no card fields.
	NFT *NFTDetail
}

// NFTItem is one line of an NFT order, copied from the product when the payment is recorded.
type NFTItem struct {
	ProductID      string `json:"product_id"`
	Name           string `json:"name"`
	Image          string `json:"image,omitempty"` // the picture path on the shop, empty on lines written before pictures
	Quantity       int    `json:"quantity"`
	UnitAmountBase int64  `json:"unit_amount_base"` // USDC base units
}

// NFTDetail is what an NFT order adds: the price in base units, where the token goes and what the chain did.
// TokenID is nil until the mint is confirmed.
type NFTDetail struct {
	Items     []NFTItem
	TotalBase int64
	DeliverTo string
	TokenID   *int64
	SettleTx  string
	MintTx    string
}

// Outcome says how a Complete call ended.
type Outcome string

// The outcomes of Complete.
const (
	// Approved: the order exists and the session is completed.
	Approved Outcome = "approved"
	// Declined: the issuer said no; the session stays open on a new attempt.
	Declined Outcome = "declined"
	// Refused: the acquirer would not take the token, or an approval had to be reversed; the session stays open on a new attempt.
	Refused Outcome = "refused"
	// Unavailable: no answer from the acquirer; nothing changed and the same request can be repeated.
	Unavailable Outcome = "unavailable"
	// NotReady: the session is not ready_for_payment.
	NotReady Outcome = "not_ready"
)

// PaymentResult is the shop's answer about the charge.
type PaymentResult struct {
	Approved      bool
	ResponseCode  string
	ApprovalCode  string
	LifecycleID   string
	TokenRejected bool
	// Reversed: the card was charged and the charge released because the session no longer fit it.
	Reversed bool
}

// Result is what Complete returns. Session is the state the decision was made on, with the change applied.
type Result struct {
	Outcome Outcome
	Session checkout.Session
	Order   *Order
	Payment PaymentResult
}

// CompleteInput is a payment request that has passed validation.
type CompleteInput struct {
	SessionID string
	Token     string
}

// Complete charges the token for the session. tx is the idempotency claim's transaction and the caller holds a
// slot at the gate. The session row stays locked from the first read to the end of tx, and the result of the
// acquirer is applied on tx, so the claim, the session, the payment and the order commit together.
//
// A pending payment for the session's current attempt is a call whose outcome is unknown; it is resolved with its
// own stored token and amount, whatever this request carries.
func (s *Service) Complete(ctx context.Context, tx pgx.Tx, in CompleteInput) (Result, error) {
	sess, err := s.sessions.Lock(ctx, tx, in.SessionID)
	if err != nil {
		return Result{}, err
	}
	if sess.Status != checkout.ReadyForPayment {
		return Result{Outcome: NotReady, Session: sess}, nil
	}
	key := authKey(sess.ID, sess.PaymentAttempt)
	pay, err := db.New(tx).GetPaymentByKey(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		pay, err = s.recordIntent(ctx, sess, key, in.Token)
	}
	if err != nil {
		return Result{}, err
	}
	return s.resolve(ctx, tx, sess, pay)
}

// recordIntent writes the pending payment on its own connection, so it commits before the acquirer is called even
// if the claim transaction later rolls back (P6). No query on the claim's transaction can see it, which is why
// the row is returned from the values written. The session row is locked here, and updates that wait for it may
// hold every other connection (they are not behind the gate), so the wait for a connection is bounded: a timeout
// is ErrBusy, which rolls back and frees the row.
func (s *Service) recordIntent(ctx context.Context, sess checkout.Session, key, token string) (db.Payment, error) {
	id, err := ids.New("pay_")
	if err != nil {
		return db.Payment{}, err
	}
	ictx, cancel := context.WithTimeout(ctx, acquirerTimeout)
	defer cancel()
	now := s.clock.Now()
	inserted, err := db.New(s.pool).InsertPendingPayment(ictx, db.InsertPendingPaymentParams{
		ID: id, SessionID: sess.ID, IdempotencyKey: key, AmountMinor: sess.TotalMinor, PaymentToken: &token, Now: now,
	})
	if err != nil {
		return db.Payment{}, fmt.Errorf("record payment intent: %w", busyOnTimeout(ctx, err))
	}
	if inserted != 1 { // the session lock makes a conflicting row impossible; fail rather than invent one
		return db.Payment{}, fmt.Errorf("record payment intent: key %s already has a payment", key)
	}
	return db.Payment{
		ID: id, SessionID: &sess.ID, Rail: "card", IdempotencyKey: key, Status: paymentPending,
		AmountMinor: &sess.TotalMinor, PaymentToken: &token, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// busyOnTimeout turns the expiry of a wait the service bounded itself into ErrBusy. The caller's own cancel or
// deadline is not the shop being busy, so it passes through.
func busyOnTimeout(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return ErrBusy
	}
	return err
}

// resolve asks the acquirer about a pending payment and applies the answer on tx. sess is the locked session as
// Lock returned it; the same snapshot decides readiness, so the clock is read once for that decision.
func (s *Service) resolve(ctx context.Context, tx pgx.Tx, sess checkout.Session, pay db.Payment) (Result, error) {
	if pay.PaymentToken == nil || pay.AmountMinor == nil {
		return Result{}, fmt.Errorf("payment %s is pending without a token or amount", pay.ID)
	}
	actx, cancel := context.WithTimeout(ctx, acquirerTimeout)
	defer cancel()
	res, err := s.acq.Authorize(actx, acquirer.AuthRequest{
		Token: *pay.PaymentToken, MerchantID: sess.MerchantID, SessionID: sess.ID,
		AmountMinor: *pay.AmountMinor, Currency: currency, Key: pay.IdempotencyKey,
	})
	out := classify(res, err)
	switch out.kind {
	case approved:
		return s.approve(ctx, tx, sess, pay, out.result)
	case declined:
		return s.settle(ctx, tx, sess, pay, paymentDeclined, out.result.ResponseCode, Declined,
			PaymentResult{ResponseCode: out.result.ResponseCode})
	case refused:
		return s.settle(ctx, tx, sess, pay, paymentRejected, "", Refused, PaymentResult{TokenRejected: true})
	case unavailable:
		return Result{Outcome: Unavailable, Session: sess}, nil
	}
	slog.ErrorContext(ctx, "acquirer refused an authorization", "code", out.code, "payment", pay.ID)
	return Result{}, fmt.Errorf("acquirer refused the authorization: %s", out.code)
}

// approve makes the order, unless the approval no longer fits the session. The session may have been canceled or
// expired since a crash, or its items changed after a 503 so its total moved off the amount authorized. Then the
// money is released and no order is made.
func (s *Service) approve(ctx context.Context, tx pgx.Tx, sess checkout.Session, pay db.Payment, res acquirer.AuthResult) (Result, error) {
	if sess.Status != checkout.ReadyForPayment || sess.TotalMinor != *pay.AmountMinor {
		rctx, cancel := context.WithTimeout(ctx, acquirerTimeout)
		defer cancel()
		if err := s.acq.Reverse(rctx, res.LifecycleID, pay.IdempotencyKey); err != nil {
			if acquirer.IsCode(err, acquirer.CodeUnavailable) {
				return Result{Outcome: Unavailable, Session: sess}, nil // still pending: the next try finds the approval again
			}
			return Result{}, fmt.Errorf("reverse an approval that no longer fits: %w", err)
		}
		return s.settle(ctx, tx, sess, pay, paymentReversed, res.ResponseCode, Refused, PaymentResult{TokenRejected: true, Reversed: true})
	}

	orderID, err := ids.New("ord_")
	if err != nil {
		return Result{}, err
	}
	items, err := json.Marshal(sess.Items)
	if err != nil {
		return Result{}, err
	}
	buyer, err := jsonOrNull(sess.Buyer)
	if err != nil {
		return Result{}, err
	}
	shipTo, err := jsonOrNull(sess.ShipTo)
	if err != nil {
		return Result{}, err
	}
	now := s.clock.Now()
	q := db.New(tx)
	if err := q.InsertOrder(ctx, db.InsertOrderParams{
		ID: orderID, Kind: kindGoods, CheckoutSessionID: sess.ID, Items: items, TotalMinor: sess.TotalMinor,
		LifecycleID: &res.LifecycleID, ApprovalCode: &res.ApprovalCode, Buyer: buyer, ShipTo: shipTo, Now: now,
	}); err != nil {
		return Result{}, fmt.Errorf("insert order: %w", err)
	}
	if err := resolvePayment(ctx, q, db.ResolvePaymentParams{
		ID: pay.ID, Status: paymentApproved, ResponseCode: &res.ResponseCode, OrderID: &orderID, Now: now,
	}); err != nil {
		return Result{}, err
	}
	done, err := s.sessions.Complete(ctx, tx, sess, orderID)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Outcome: Approved, Session: done,
		Order: &Order{
			ID: orderID, Kind: kindGoods, CheckoutSessionID: sess.ID, Items: sess.Items, TotalMinor: sess.TotalMinor,
			Status: statusPaid, LifecycleID: res.LifecycleID, ApprovalCode: res.ApprovalCode, CreatedAt: now,
		},
		Payment: PaymentResult{Approved: true, ResponseCode: res.ResponseCode, ApprovalCode: res.ApprovalCode, LifecycleID: res.LifecycleID},
	}, nil
}

// settle ends a payment that did not make an order: the row is closed, its token cleared, and the session moves
// to a new attempt so the next try gets a fresh authorization key.
func (s *Service) settle(ctx context.Context, tx pgx.Tx, sess checkout.Session, pay db.Payment, status, code string, outcome Outcome, result PaymentResult) (Result, error) {
	var responseCode *string
	if code != "" {
		responseCode = &code
	}
	if err := resolvePayment(ctx, db.New(tx), db.ResolvePaymentParams{ID: pay.ID, Status: status, ResponseCode: responseCode, Now: s.clock.Now()}); err != nil {
		return Result{}, err
	}
	next, err := s.sessions.NextAttempt(ctx, tx, sess)
	if err != nil {
		return Result{}, err
	}
	return Result{Outcome: outcome, Session: next, Payment: result}, nil
}

// resolvePayment closes a pending payment. Zero rows means something else closed it, which the session lock should
// make impossible, so the transaction rolls back instead of going on with a payment in an unknown state.
func resolvePayment(ctx context.Context, q *db.Queries, arg db.ResolvePaymentParams) error {
	n, err := q.ResolvePayment(ctx, arg)
	if err != nil {
		return fmt.Errorf("resolve payment: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("resolve payment %s: it is not pending", arg.ID)
	}
	return nil
}

// Get reads an order.
func (s *Service) Get(ctx context.Context, q db.DBTX, id string) (Order, error) {
	if !ValidOrderID(id) {
		return Order{}, ErrNotFound
	}
	row, err := db.New(q).GetOrder(ctx, id)
	o, err := fromRow(row, err)
	return s.withChainTxs(ctx, q, o, err)
}

// withChainTxs adds an NFT order's transaction hashes, which live on its payment.
func (s *Service) withChainTxs(ctx context.Context, q db.DBTX, o Order, err error) (Order, error) {
	if err != nil || o.NFT == nil {
		return o, err
	}
	pay, err := db.New(q).GetPaymentByOrder(ctx, o.ID)
	if err != nil {
		return Order{}, fmt.Errorf("read payment of order %s: %w", o.ID, err)
	}
	o.NFT.SettleTx, o.NFT.MintTx = deref(pay.SettleTx), deref(pay.MintTx)
	return o, nil
}

// Ship takes the money for a paid goods order and marks it shipped. tx is the caller's transaction and the caller
// holds a slot at the gate. The order row is locked first, so two ships of one order run one after the other; the
// capture is keyed by the order ID, so even a repeat after a crash captures once. A shipped or settled order comes back
// unchanged; an NFT order, or a goods order in any other state, is ErrWrongState.
func (s *Service) Ship(ctx context.Context, tx pgx.Tx, id string) (Order, error) {
	if !ValidOrderID(id) {
		return Order{}, ErrNotFound
	}
	q := db.New(tx)
	row, err := q.LockOrder(ctx, id)
	cur, err := fromRow(row, err)
	switch {
	case err != nil:
		return Order{}, err
	case cur.Kind != kindGoods:
		return Order{}, ErrWrongState
	case cur.Status == statusShipped || cur.Status == statusSettled:
		return cur, nil
	case cur.Status != statusPaid:
		return Order{}, ErrWrongState
	}
	cctx, cancel := context.WithTimeout(ctx, acquirerTimeout)
	defer cancel()
	capture, err := s.acq.Capture(cctx, cur.LifecycleID, cur.TotalMinor, true, cur.ID)
	if err != nil {
		return Order{}, stepError("capture", cur.ID, err)
	}
	now := s.clock.Now()
	if err := q.MarkOrderShipped(ctx, db.MarkOrderShippedParams{ID: cur.ID, CaptureID: &capture.CaptureID, CaptureBusinessDate: dateOrNil(capture.BusinessDate), Now: &now}); err != nil {
		return Order{}, fmt.Errorf("mark order %s shipped: %w", cur.ID, err)
	}
	cur.Status, cur.CaptureID, cur.ShippedAt = statusShipped, capture.CaptureID, &now
	return cur, nil
}

// Refund gives the money back for a paid, shipped or settled goods order. tx is the idempotency claim's transaction and the
// caller holds a slot at the gate.
//
// The intent comes first: the order moves to refunding on its own connection, so the move survives a 503, an error
// or a crash, and the reconciler finishes it (ADR 0032). The claim's transaction has not touched the order row yet,
// so that update never waits on a lock of its own; a ship holding the row delays it, and the wait is bounded like
// the payment intent's. A refunded order comes back unchanged; an NFT order, or one in any other state, is
// ErrWrongState.
func (s *Service) Refund(ctx context.Context, tx pgx.Tx, id string) (Order, error) {
	if !ValidOrderID(id) {
		return Order{}, ErrNotFound
	}
	ictx, cancel := context.WithTimeout(ctx, acquirerTimeout)
	defer cancel()
	if err := db.New(s.pool).MarkOrderRefunding(ictx, db.MarkOrderRefundingParams{ID: id, Now: s.clock.Now()}); err != nil {
		return Order{}, fmt.Errorf("record refund intent: %w", err)
	}
	return s.refundLocked(ctx, tx, id)
}

// refundLocked locks the order and, if it is refunding, sends its refund. The route and the reconciler both end
// here, so the status read under the lock decides, whoever came first.
func (s *Service) refundLocked(ctx context.Context, tx pgx.Tx, id string) (Order, error) {
	row, err := db.New(tx).LockOrder(ctx, id)
	cur, err := fromRow(row, err)
	switch {
	case err != nil:
		return Order{}, err
	case cur.Kind != kindGoods:
		return Order{}, ErrWrongState
	case cur.Status == statusRefunded:
		return cur, nil
	case cur.Status != statusRefunding:
		return Order{}, ErrWrongState
	}
	return s.sendRefund(ctx, tx, cur)
}

// sendRefund makes the one money call a refunding order needs, keyed by the order ID, and marks it refunded on tx.
// The row decides the call: no capture ID means the authorization is reversed, a capture ID means the capture is
// refunded in full.
func (s *Service) sendRefund(ctx context.Context, tx pgx.Tx, cur Order) (Order, error) {
	if cur.CaptureID == "" {
		rctx, cancel := context.WithTimeout(ctx, acquirerTimeout)
		err := s.acq.Reverse(rctx, cur.LifecycleID, cur.ID)
		cancel()
		if err == nil {
			return s.markRefunded(ctx, tx, cur)
		}
		if !acquirer.IsCode(err, acquirer.CodeInvalidState) {
			return Order{}, stepError("reverse", cur.ID, err)
		}
		// A ship captured and crashed before it marked the order. Replaying its exact capture under the same key
		// moves no money and returns the capture ID, so the refund below is the only money movement (ADR 0032).
		cctx, cancel := context.WithTimeout(ctx, acquirerTimeout)
		capture, err := s.acq.Capture(cctx, cur.LifecycleID, cur.TotalMinor, true, cur.ID)
		cancel()
		if err != nil {
			return Order{}, stepError("replay the capture of", cur.ID, err)
		}
		cur.CaptureID = capture.CaptureID
	}
	fctx, cancel := context.WithTimeout(ctx, acquirerTimeout)
	defer cancel()
	if _, err := s.acq.Refund(fctx, cur.LifecycleID, cur.TotalMinor, cur.ID); err != nil {
		return Order{}, stepError("refund", cur.ID, err)
	}
	return s.markRefunded(ctx, tx, cur)
}

func (s *Service) markRefunded(ctx context.Context, tx pgx.Tx, cur Order) (Order, error) {
	var captureID *string
	if cur.CaptureID != "" {
		captureID = &cur.CaptureID
	}
	n, err := db.New(tx).MarkOrderRefunded(ctx, db.MarkOrderRefundedParams{ID: cur.ID, CaptureID: captureID, Now: s.clock.Now()})
	if err != nil {
		return Order{}, fmt.Errorf("mark order %s refunded: %w", cur.ID, err)
	}
	if n != 1 { // the row lock makes this impossible; fail rather than report a refund that was not recorded
		return Order{}, fmt.Errorf("mark order %s refunded: it is not refunding", cur.ID)
	}
	cur.Status = statusRefunded
	return cur, nil
}

// stepError turns an acquirer failure on an order step into ErrAcquirerUnavailable, or wraps it.
func stepError(step, orderID string, err error) error {
	if acquirer.IsCode(err, acquirer.CodeUnavailable) {
		return ErrAcquirerUnavailable
	}
	return fmt.Errorf("%s order %s: %w", step, orderID, err)
}

func fromRow(row db.Order, err error) (Order, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("read order: %w", err)
	}
	o := Order{ID: row.ID, Kind: row.Kind, Status: row.Status, CreatedAt: row.CreatedAt, ShippedAt: row.ShippedAt}
	if row.Kind == kindNFT {
		o.NFT = &NFTDetail{TotalBase: derefInt(row.TotalBase), DeliverTo: deref(row.DeliverTo), TokenID: row.TokenID}
		if err := json.Unmarshal(row.Items, &o.NFT.Items); err != nil {
			return Order{}, fmt.Errorf("decode order items: %w", err)
		}
		return o, nil
	}
	o.CheckoutSessionID, o.TotalMinor = deref(row.CheckoutSessionID), derefInt(row.TotalMinor)
	o.LifecycleID, o.ApprovalCode, o.CaptureID = deref(row.LifecycleID), deref(row.ApprovalCode), deref(row.CaptureID)
	if err := json.Unmarshal(row.Items, &o.Items); err != nil {
		return Order{}, fmt.Errorf("decode order items: %w", err)
	}
	return o, nil
}

// jsonOrNull encodes v, or gives nil (SQL null, not JSON null) when v is a nil pointer.
func jsonOrNull[T any](v *T) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefInt(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// dateOrNil is a business date the acquirer sent, or nil when it is not a YYYY-MM-DD date, so a stray value never fails
// the step that has just taken the money.
func dateOrNil(s string) *string {
	if _, err := time.Parse(time.DateOnly, s); err != nil {
		return nil
	}
	return &s
}
