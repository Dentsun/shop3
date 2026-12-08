package orders

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/idempotency"
)

const (
	// CardHandlerID names the shop's one card payment handler: a token from the acquirer, never a card number.
	CardHandlerID = "card_tokenized"
	// MaxTokenLength is the longest payment token the shop accepts, in bytes.
	MaxTokenLength = 512
)

// ValidToken reports whether token is 1 to MaxTokenLength bytes of text a Postgres column takes.
func ValidToken(token string) bool {
	return token != "" && len(token) <= MaxTokenLength && utf8.ValidString(token) && !strings.ContainsRune(token, 0)
}

// Pay is the payment step the complete API route and the Bag page share. It takes a slot at the gate, or returns
// ErrBusy after waiting gateWait for one, then runs
// Complete once per (caller, route, key) under the idempotency claim, and reply turns the outcome into the stored
// reply. The fingerprint is the keyed one of the card handler and the token, so the same key with another token is
// idempotency.ErrConflict.
func (s *Service) Pay(ctx context.Context, keys *idempotency.Store, caller, route, key string, in CompleteInput,
	reply func(Result, error) (idempotency.Reply, error)) (idempotency.Reply, bool, error) {
	// A slot at the gate first: a payment holds a connection and then waits on the acquirer, which may need another.
	gctx, cancel := context.WithTimeout(ctx, gateWait)
	release, err := s.Admit(gctx)
	cancel()
	if err != nil {
		return idempotency.Reply{}, false, busyOnTimeout(ctx, err)
	}
	defer release()
	return keys.Run(ctx, caller, route, key, s.Fingerprint(CardHandlerID, in.Token), func(tx pgx.Tx) (idempotency.Reply, error) {
		return reply(s.Complete(ctx, tx, in))
	})
}
