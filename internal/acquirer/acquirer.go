// Package acquirer is the shop's view of its card acquirer: the interface both adapters implement and the types
// they exchange. The wire contract is internal/api/acquirer.openapi.yaml.
package acquirer

import (
	"context"
	"errors"
	"fmt"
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
}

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
