// Package idempotency runs a change at most once per (caller, route, key) and replays its stored reply.
//
// The key is claimed first, inside the transaction that makes the change, and the reply is stored in that same
// transaction. A second request with the same key waits on the claim (Postgres blocks the conflicting insert until
// the first transaction ends): if the first committed, the second replays its reply; if it rolled back, the second
// runs the change itself.
package idempotency

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/db"
)

// ErrConflict means the key was already used for a different request body.
var ErrConflict = errors.New("idempotency key was used with a different request")

// Reply is an HTTP reply to store and replay.
type Reply struct {
	Status int
	Body   []byte
}

// maxKeyRunes is the longest key, in characters.
const maxKeyRunes = 255

// ValidKey reports whether key is 1 to 255 characters of text a Postgres column takes: valid UTF-8 with no NUL.
func ValidKey(key string) bool {
	n := utf8.RuneCountInString(key)
	return n > 0 && n <= maxKeyRunes && utf8.ValidString(key) && !strings.ContainsRune(key, 0)
}

// Store claims keys in Postgres.
type Store struct{ pool *pgxpool.Pool }

// New returns a Store on the pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Run executes fn in a transaction under the claim on (caller, route, key). fingerprint identifies the request
// body. fn must use only the transaction it is given: a second pool connection could deadlock under load. There are
// two exceptions, each an intent written on its own connection before the acquirer is called: the payment intent
// (ADR 0023) and the refund intent (ADR 0032).
//
// A 2xx reply is stored and committed. Any other reply, or an error, rolls everything back, claim included, so a
// retry with the same key runs again. replayed is true when the reply came from storage.
func (s *Store) Run(ctx context.Context, caller, route, key string, fingerprint []byte,
	fn func(tx pgx.Tx) (Reply, error)) (reply Reply, replayed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Reply{}, false, fmt.Errorf("idempotency: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)

	claimed, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		Caller: caller, Route: route, Key: key, Fingerprint: fingerprint,
	})
	if err != nil {
		return Reply{}, false, fmt.Errorf("idempotency claim: %w", err)
	}
	if claimed == 0 {
		stored, err := q.GetIdempotencyReply(ctx, db.GetIdempotencyReplyParams{Caller: caller, Route: route, Key: key})
		if err != nil {
			return Reply{}, false, fmt.Errorf("idempotency read: %w", err)
		}
		if !bytes.Equal(stored.Fingerprint, fingerprint) {
			return Reply{}, false, ErrConflict
		}
		return Reply{Status: int(stored.Status), Body: stored.Body}, true, nil
	}

	reply, err = fn(tx)
	if err != nil || reply.Status < http.StatusOK || reply.Status >= http.StatusMultipleChoices {
		return reply, false, err
	}
	if err := q.StoreIdempotencyReply(ctx, db.StoreIdempotencyReplyParams{
		Caller: caller, Route: route, Key: key, Status: int32(reply.Status), Body: reply.Body, //nolint:gosec // an HTTP status fits int32
	}); err != nil {
		return Reply{}, false, fmt.Errorf("idempotency store: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Reply{}, false, fmt.Errorf("idempotency commit: %w", err)
	}
	return reply, false, nil
}
