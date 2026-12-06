package x402

import (
	"context"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
)

// Store records accepted payments.
type Store struct {
	pool  *pgxpool.Pool
	clock clock.Clock
}

// NewStore returns a Store on pool.
func NewStore(pool *pgxpool.Pool, c clock.Clock) *Store { return &Store{pool: pool, clock: c} }

// Record is the last check and the acceptance in one statement: it stores the payment as pending, unless this
// (payer, nonce) was accepted before, which is the CodePaymentUsed refusal. Nothing is written for a payment that
// failed an earlier check, because Verify runs first. deliverTo is the address that will receive the token.
func (s *Store) Record(ctx context.Context, v Verified, productID, deliverTo string) (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("payment id: %w", err)
	}
	id := "pay_" + hex.EncodeToString(u[:])
	n, err := db.New(s.pool).InsertX402Payment(ctx, db.InsertX402PaymentParams{
		ID: id, IdempotencyKey: "x402:" + v.Payer + ":" + v.Nonce, Payer: &v.Payer, Nonce: &v.Nonce,
		ProductID: &productID, DeliverTo: &deliverTo, AmountBase: &v.Value, Now: s.clock.Now(),
	})
	if err != nil {
		return "", fmt.Errorf("record x402 payment: %w", err)
	}
	if n == 0 {
		return "", Refuse(CodePaymentUsed)
	}
	return id, nil
}
