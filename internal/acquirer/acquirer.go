// Package acquirer is the shop's view of its card acquirer: the interface both adapters implement and the types
// they exchange. The wire contract is internal/api/acquirer.openapi.yaml.
package acquirer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Acquirer charges tokens the payer got from the payment provider. Amounts are minor units (cents) and
// currencies are uppercase ISO 4217. Every call carries a key the acquirer dedupes on.
type Acquirer interface {
	// Name is the provider name published in checkout sessions: "mock" or "network-sim".
	Name() string
	// Authorize asks the card. A decline is a result with Approved false, not an error. A refused token is an
	// *Error with CodeTokenRejected. r.Key is "<session id>:<attempt>".
	Authorize(ctx context.Context, r AuthRequest) (AuthResult, error)
	// Reverse voids an authorization that will not be captured. It is safe to repeat.
	Reverse(ctx context.Context, lifecycleID, key string) error
	// Capture takes the money, in full or in part. final closes the authorization to further captures.
	Capture(ctx context.Context, lifecycleID string, amountMinor int64, final bool, key string) (CaptureResult, error)
	// Refund returns captured money.
	Refund(ctx context.Context, lifecycleID string, amountMinor int64, key string) (RefundResult, error)
	// Payouts lists the payouts of the shop's merchant with a business date from from to to, both included, at most 31
	// days. It only reads. An acquirer without the route is ErrNoPayouts.
	Payouts(ctx context.Context, from, to time.Time) ([]Payout, error)
}

// Payout is one payout of a business day: what the acquirer paid the merchant for the day's captures. PayoutMinor
// is the whole day's payout, not one order's share. Only a PayoutConfirmed payout carries a final TxHash.
type Payout struct {
	BusinessDate        string // YYYY-MM-DD
	Status              string
	Currency            string
	PayoutMinor         int64
	TxHash              string
	CaptureLifecycleIDs []string
}

// PayoutConfirmed is the Payout status of a transfer ten blocks deep; the other statuses mean not yet or never paid.
const PayoutConfirmed = "confirmed"

// ErrNoPayouts means the acquirer has no payout route (an older network-sim answers 404), so the shop has none to see.
var ErrNoPayouts = errors.New("acquirer: no payout route")

// AuthRequest asks to charge Token for AmountMinor.
type AuthRequest struct {
	Token       string
	MerchantID  string
	SessionID   string
	AmountMinor int64
	Currency    string
	Key         string
}

// AuthResult is the issuer's answer. ApprovalCode is empty unless Approved. A timeout at the issuer is a
// decline with ResponseCode "91", stored under the same key.
type AuthResult struct {
	Approved     bool
	ResponseCode string
	ApprovalCode string
	LifecycleID  string
}

// CaptureResult names the queued clearing record.
type CaptureResult struct {
	CaptureID    string
	BusinessDate string
}

// RefundResult names the queued refund record.
type RefundResult struct {
	RefundID     string
	BusinessDate string
}

// The values of the contract's Error.error field.
const (
	CodeInvalidRequest      = "invalid_request"
	CodeUnauthorized        = "unauthorized"
	CodeMerchantMismatch    = "merchant_mismatch"
	CodeNotFound            = "not_found"
	CodeIdempotencyConflict = "idempotency_conflict"
	CodeInvalidState        = "invalid_state"
	CodeInvalidCard         = "invalid_card"
	CodeUnknownMerchant     = "unknown_merchant"
	CodeTokenRejected       = "token_rejected"
	CodeAmountExceedsLimit  = "amount_exceeds_limit"
	CodeRateLimited         = "rate_limited"
	CodeUnavailable         = "acquirer_unavailable"
)

// Error is a refusal the acquirer sent: Code is the contract's error value, Message is for people.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("acquirer: %s: %s", e.Code, e.Message) }

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
