package checkout

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
)

// SessionTTL is how long a session stays open after its last change.
const SessionTTL = 15 * time.Minute

// ErrNotFound means no session has the ID. A malformed ID is the same error.
var ErrNotFound = errors.New("checkout session not found")

var idPattern = regexp.MustCompile(`^cs_[0-9a-f]{32}$`)

// ValidID reports whether id has the shape of a session ID, so a caller can refuse a malformed one before any database work.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Session is a checkout session. Status is the effective status at the time it was read, so an expired
// session already reads canceled.
type Session struct {
	ID              string
	Status          Status
	Currency        string
	Items           []Item
	TotalMinor      int64
	Messages        []Message
	MerchantID      string
	PaymentProvider string
	PaymentAttempt  int
	ExpiresAt       time.Time
	OrderID         *string
	Version         int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Service runs checkout sessions. Every method takes the connection to use, so a caller that holds a transaction
// (for example the idempotency claim) keeps every query on it and never takes a second pool connection.
// Update and Cancel take a transaction, not any connection: they read under a row lock, which only holds inside
// one.
type Service struct {
	clock      clock.Clock
	merchantID string
	provider   string
}

// NewService returns a Service. merchantID and provider (the acquirer's name) are copied into each new session.
func NewService(c clock.Clock, merchantID, provider string) *Service {
	return &Service{clock: c, merchantID: merchantID, provider: provider}
}

// Create makes a session from the requested items.
func (s *Service) Create(ctx context.Context, q db.DBTX, in []ItemInput) (Session, error) {
	items, msgs, total, err := price(ctx, productsIn(q), in)
	if err != nil {
		return Session{}, err
	}
	status, err := Next(New, readiness(msgs))
	if err != nil {
		return Session{}, err
	}
	id, err := newID()
	if err != nil {
		return Session{}, err
	}
	now := s.clock.Now()
	itemsJSON, msgsJSON, err := marshal(items, msgs)
	if err != nil {
		return Session{}, err
	}
	if err := db.New(q).InsertCheckoutSession(ctx, db.InsertCheckoutSessionParams{
		ID: id, Status: string(status), LineItems: itemsJSON, Messages: msgsJSON, TotalMinor: total,
		MerchantID: s.merchantID, PaymentProvider: s.provider, ExpiresAt: now.Add(SessionTTL), Now: now,
	}); err != nil {
		return Session{}, fmt.Errorf("insert checkout session: %w", err)
	}
	return s.Get(ctx, q, id)
}

// Update replaces the session's items and restarts its 15 minutes. A session that is completed, canceled or
// expired is ErrNotOpen.
func (s *Service) Update(ctx context.Context, tx pgx.Tx, id string, in []ItemInput) (Session, error) {
	cur, err := s.lock(ctx, tx, id)
	if err != nil {
		return Session{}, err
	}
	items, msgs, total, err := price(ctx, productsIn(tx), in)
	if err != nil {
		return Session{}, err
	}
	status, err := Next(cur.Status, readiness(msgs))
	if err != nil {
		return Session{}, err
	}
	now := s.clock.Now()
	itemsJSON, msgsJSON, err := marshal(items, msgs)
	if err != nil {
		return Session{}, err
	}
	if err := db.New(tx).ReplaceCheckoutSessionItems(ctx, db.ReplaceCheckoutSessionItemsParams{
		ID: id, Status: string(status), LineItems: itemsJSON, Messages: msgsJSON, TotalMinor: total,
		ExpiresAt: now.Add(SessionTTL), Now: now,
	}); err != nil {
		return Session{}, fmt.Errorf("update checkout session: %w", err)
	}
	return s.Get(ctx, tx, id)
}

// Cancel closes a session that has not completed. Canceling a canceled or expired session succeeds and changes
// nothing visible; a completed one is ErrNotCancelable.
func (s *Service) Cancel(ctx context.Context, tx pgx.Tx, id string) (Session, error) {
	cur, err := s.lock(ctx, tx, id)
	if err != nil {
		return Session{}, err
	}
	next, err := Next(cur.Status, Cancel)
	if err != nil {
		return Session{}, err
	}
	if cur.Status == next {
		return cur, nil // already canceled, or expired: nothing to write
	}
	if err := db.New(tx).CancelCheckoutSession(ctx, db.CancelCheckoutSessionParams{ID: id, Now: s.clock.Now()}); err != nil {
		return Session{}, fmt.Errorf("cancel checkout session: %w", err)
	}
	return s.Get(ctx, tx, id)
}

// Get reads a session as it is now.
func (s *Service) Get(ctx context.Context, q db.DBTX, id string) (Session, error) {
	if !idPattern.MatchString(id) {
		return Session{}, ErrNotFound
	}
	row, err := db.New(q).GetCheckoutSession(ctx, id)
	return s.fromRow(row, err)
}

// lock reads the session under a row lock, with its status already effective.
func (s *Service) lock(ctx context.Context, q db.DBTX, id string) (Session, error) {
	if !idPattern.MatchString(id) {
		return Session{}, ErrNotFound
	}
	row, err := db.New(q).LockCheckoutSession(ctx, id)
	return s.fromRow(row, err)
}

func (s *Service) fromRow(row db.CheckoutSession, err error) (Session, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("read checkout session: %w", err)
	}
	out := Session{
		ID: row.ID, Status: EffectiveStatus(Status(row.Status), row.ExpiresAt, s.clock.Now()), Currency: row.Currency,
		TotalMinor: row.TotalMinor, MerchantID: row.MerchantID, PaymentProvider: row.PaymentProvider,
		PaymentAttempt: int(row.PaymentAttempt), ExpiresAt: row.ExpiresAt, OrderID: row.OrderID,
		Version: int(row.Version), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if err := json.Unmarshal(row.LineItems, &out.Items); err != nil {
		return Session{}, fmt.Errorf("decode line items: %w", err)
	}
	if err := json.Unmarshal(row.Messages, &out.Messages); err != nil {
		return Session{}, fmt.Errorf("decode messages: %w", err)
	}
	return out, nil
}

func productsIn(q db.DBTX) lookupFunc {
	return func(ctx context.Context, id string) (catalog.Product, error) { return catalog.GetIn(ctx, q, id) }
}

func readiness(msgs []Message) Event {
	if len(msgs) == 0 {
		return ItemsReady
	}
	return ItemsNotReady
}

func marshal(items []Item, msgs []Message) (itemsJSON, msgsJSON []byte, err error) {
	if itemsJSON, err = json.Marshal(items); err != nil {
		return nil, nil, err
	}
	msgsJSON, err = json.Marshal(msgs)
	return itemsJSON, msgsJSON, err
}

// newID returns "cs_" and a UUIDv7 in 32 hex digits.
func newID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("session id: %w", err)
	}
	return "cs_" + hex.EncodeToString(u[:]), nil
}
