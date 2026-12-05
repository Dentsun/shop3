package mock

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/idempotency"
)

const maxTokenLife = 5 * time.Minute

// The authorization statuses stored in mock_authorizations.
const (
	statusApproved = "approved"
	statusDeclined = "declined"
	statusTimedOut = "timed_out"
	statusReversed = "reversed"
)

type tokenRequest struct {
	Card struct {
		Number string `json:"number"`
		Expiry string `json:"expiry"`
	} `json:"card"`
	Allowance struct {
		MerchantID        string    `json:"merchant_id"`
		CheckoutSessionID string    `json:"checkout_session_id"`
		MaxAmountMinor    int64     `json:"max_amount_minor"`
		Currency          string    `json:"currency"`
		ExpiresAt         time.Time `json:"expires_at"`
	} `json:"allowance"`
}

type tokenReply struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type authorizationRequest struct {
	Token             string `json:"token"`
	MerchantID        string `json:"merchant_id"`
	CheckoutSessionID string `json:"checkout_session_id"`
	AmountMinor       int64  `json:"amount_minor"`
	Currency          string `json:"currency"`
}

type authorizationReply struct {
	Approved     bool   `json:"approved"`
	ResponseCode string `json:"response_code"`
	ApprovalCode string `json:"approval_code,omitempty"`
	LifecycleID  string `json:"lifecycle_id"`
}

type reversalRequest struct {
	LifecycleID string `json:"lifecycle_id"`
}

type captureRequest struct {
	LifecycleID string `json:"lifecycle_id"`
	AmountMinor int64  `json:"amount_minor"`
	Final       *bool  `json:"final"`
}

type refundRequest struct {
	LifecycleID string `json:"lifecycle_id"`
	AmountMinor int64  `json:"amount_minor"`
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func (s *Server) validateToken(req tokenRequest) *idempotency.Reply {
	a := req.Allowance
	var problem string
	switch {
	case !cardNumberPattern.MatchString(req.Card.Number):
		problem = "card.number must be 12 to 19 digits"
	case !expiryPattern.MatchString(req.Card.Expiry):
		problem = "card.expiry must be YYMM"
	case !validMerchantID(a.MerchantID):
		problem = "allowance.merchant_id must be 1 to 15 characters with no leading or trailing space"
	case !validSessionID(a.CheckoutSessionID):
		problem = "allowance.checkout_session_id must be 1 to 128 characters"
	case !validAmount(a.MaxAmountMinor):
		problem = "allowance.max_amount_minor must be 1 to 999999999999"
	case !currencyPattern.MatchString(a.Currency):
		problem = "allowance.currency must be an uppercase ISO 4217 code"
	case !a.ExpiresAt.After(s.clock.Now()) || a.ExpiresAt.After(s.clock.Now().Add(maxTokenLife)):
		problem = "allowance.expires_at must be in the future and at most five minutes ahead"
	}
	if problem != "" {
		r := badRequest(problem)
		return &r
	}
	var r idempotency.Reply
	switch _, known := cards[req.Card.Number]; {
	case !known:
		r = refuse(http.StatusUnprocessableEntity, acquirer.CodeInvalidCard, "card.number is not a test card")
	case a.MerchantID != s.cfg.MerchantID:
		r = refuse(http.StatusUnprocessableEntity, acquirer.CodeUnknownMerchant, "merchant_id is not a known merchant")
	default:
		return nil
	}
	return &r
}

// canonicalToken stands in for the card number with the rule it resolves to, so no hash of a card number is stored.
func (s *Server) canonicalToken(req tokenRequest) any {
	a := req.Allowance
	a.ExpiresAt = a.ExpiresAt.UTC()
	return struct {
		Rule      string `json:"rule"`
		Expiry    string `json:"expiry"`
		Allowance any    `json:"allowance"`
	}{cards[req.Card.Number], req.Card.Expiry, a}
}

// sweptTokens removes expired tokens and their stored replies before a token call. The reply holds the token itself,
// which the contract has deleted when the token expires; a repeat after that point is a 400 anyway, since the same
// body carries an expires_at that has passed, so the delay until the next token call is not visible to callers.
func (s *Server) sweptTokens(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := db.New(s.pool).SweepExpiredMockTokens(r.Context(), db.SweepExpiredMockTokensParams{
			Route: "POST " + pathTokens, CallerPrefix: callerPrefix, Now: s.clock.Now(),
		})
		if err != nil {
			slog.WarnContext(r.Context(), "mock acquirer: sweeping expired tokens failed", "error", err)
		}
		next(w, r)
	}
}

func (s *Server) createToken(ctx context.Context, q *db.Queries, key string, req tokenRequest) (idempotency.Reply, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return idempotency.Reply{}, err
	}
	token := "pt_" + hex.EncodeToString(raw)
	a := req.Allowance
	err := q.InsertMockToken(ctx, db.InsertMockTokenParams{
		TokenHash: hashToken(token), MerchantID: a.MerchantID, CheckoutSessionID: a.CheckoutSessionID,
		MaxAmountMinor: a.MaxAmountMinor, Currency: a.Currency, ResponseCode: cards[req.Card.Number],
		ExpiresAt: a.ExpiresAt.UTC(), IdempotencyKey: key,
	})
	if err != nil {
		return idempotency.Reply{}, err
	}
	return mustReply(http.StatusCreated, tokenReply{Token: token, ExpiresAt: a.ExpiresAt.UTC()}), nil
}

func (s *Server) validateAuthorization(req authorizationRequest) *idempotency.Reply {
	var problem string
	switch {
	case len(req.Token) < 32 || len(req.Token) > 128 || !validText(req.Token):
		problem = "token must be 32 to 128 characters"
	case !validMerchantID(req.MerchantID):
		problem = "merchant_id must be 1 to 15 characters with no leading or trailing space"
	case !validSessionID(req.CheckoutSessionID):
		problem = "checkout_session_id must be 1 to 128 characters"
	case !validAmount(req.AmountMinor):
		problem = "amount_minor must be 1 to 999999999999"
	case !currencyPattern.MatchString(req.Currency):
		problem = "currency must be an uppercase ISO 4217 code"
	}
	if problem != "" {
		r := badRequest(problem)
		return &r
	}
	if req.MerchantID != s.cfg.MerchantID {
		r := refuse(http.StatusForbidden, acquirer.CodeMerchantMismatch, "merchant_id does not match the API key")
		return &r
	}
	return nil
}

// authorize checks the token, spends it and answers by the card's rule. A decline and the issuer timeout are 200
// replies, stored like an approval.
func (s *Server) authorize(ctx context.Context, q *db.Queries, _ string, req authorizationRequest) (idempotency.Reply, error) {
	hash := hashToken(req.Token)
	tok, err := q.LockMockToken(ctx, hash)
	now := s.clock.Now()
	rejected := func(why string) (idempotency.Reply, error) {
		return refuse(http.StatusUnprocessableEntity, acquirer.CodeTokenRejected, why), nil
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return rejected("the token is unknown")
	case err != nil:
		return idempotency.Reply{}, err
	case tok.UsedAt != nil:
		return rejected("the token has already been used")
	case !now.Before(tok.ExpiresAt):
		return rejected("the token has expired")
	case tok.MerchantID != req.MerchantID:
		return rejected("the token belongs to another merchant")
	case tok.CheckoutSessionID != req.CheckoutSessionID:
		return rejected("the token belongs to another checkout session")
	case req.Currency != tok.Currency:
		return rejected("the currency is not the token's")
	case req.AmountMinor > tok.MaxAmountMinor:
		return rejected("the amount is over the token's maximum")
	}
	if err := q.SpendMockToken(ctx, db.SpendMockTokenParams{Now: &now, TokenHash: hash}); err != nil {
		return idempotency.Reply{}, err
	}
	seq, err := q.NextMockLifecycleSeq(ctx)
	if err != nil {
		return idempotency.Reply{}, err
	}
	out := authorizationReply{
		ResponseCode: tok.ResponseCode, Approved: tok.ResponseCode == responseApproved,
		LifecycleID: fmt.Sprintf("%s%07d", now.Format("20060102"), seq),
	}
	status := statusDeclined
	var approval *string
	switch {
	case out.Approved:
		raw := make([]byte, 3)
		if _, err := rand.Read(raw); err != nil {
			return idempotency.Reply{}, err
		}
		out.ApprovalCode = strings.ToUpper(hex.EncodeToString(raw))
		status, approval = statusApproved, &out.ApprovalCode
	case tok.ResponseCode == responseTimeout:
		status = statusTimedOut
	}
	err = q.InsertMockAuthorization(ctx, db.InsertMockAuthorizationParams{
		LifecycleID: out.LifecycleID, MerchantID: req.MerchantID, AmountMinor: req.AmountMinor,
		ResponseCode: tok.ResponseCode, Status: status, ApprovalCode: approval, Now: now,
	})
	if err != nil {
		return idempotency.Reply{}, err
	}
	return mustReply(http.StatusOK, out), nil
}

func validLifecycle(id string) bool { return lifecyclePattern.MatchString(id) }

func validateReversal(req reversalRequest) *idempotency.Reply {
	if !validLifecycle(req.LifecycleID) {
		r := badRequest("lifecycle_id must be 15 digits")
		return &r
	}
	return nil
}

func validateCapture(req captureRequest) *idempotency.Reply {
	switch {
	case !validLifecycle(req.LifecycleID):
		r := badRequest("lifecycle_id must be 15 digits")
		return &r
	case !validAmount(req.AmountMinor):
		r := badRequest("amount_minor must be 1 to 999999999999")
		return &r
	case req.Final == nil:
		r := badRequest("final is required")
		return &r
	}
	return nil
}

func validateRefund(req refundRequest) *idempotency.Reply {
	return validateCapture(captureRequest{LifecycleID: req.LifecycleID, AmountMinor: req.AmountMinor, Final: new(bool)})
}

// lock reads the merchant's authorization under a row lock, or answers 404.
func (s *Server) lock(ctx context.Context, q *db.Queries, id string) (db.MockAuthorization, *idempotency.Reply, error) {
	auth, err := q.LockMockAuthorization(ctx, db.LockMockAuthorizationParams{LifecycleID: id, MerchantID: s.cfg.MerchantID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		r := refuse(http.StatusNotFound, acquirer.CodeNotFound, "no such authorization")
		return auth, &r, nil
	case err != nil:
		return auth, nil, err
	}
	return auth, nil, nil
}

func invalidState(why string) (idempotency.Reply, error) {
	return refuse(http.StatusConflict, acquirer.CodeInvalidState, why), nil
}

func exceeds(why string) (idempotency.Reply, error) {
	return refuse(http.StatusUnprocessableEntity, acquirer.CodeAmountExceedsLimit, why), nil
}

// reverse releases what is held. It always succeeds, except after a capture, and repeating it changes nothing.
func (s *Server) reverse(ctx context.Context, q *db.Queries, _ string, req reversalRequest) (idempotency.Reply, error) {
	auth, notFound, err := s.lock(ctx, q, req.LifecycleID)
	switch {
	case err != nil:
		return idempotency.Reply{}, err
	case notFound != nil:
		return *notFound, nil
	case auth.CapturedMinor > 0:
		return invalidState("the authorization has been captured")
	}
	if auth.Status == statusApproved {
		if err := q.ReverseMockAuthorization(ctx, auth.LifecycleID); err != nil {
			return idempotency.Reply{}, err
		}
	}
	return mustReply(http.StatusOK, struct {
		ResponseCode string `json:"response_code"`
	}{responseApproved}), nil
}

// capture only counts: the mock keeps no clearing file.
func (s *Server) capture(ctx context.Context, q *db.Queries, _ string, req captureRequest) (idempotency.Reply, error) {
	auth, notFound, err := s.lock(ctx, q, req.LifecycleID)
	switch {
	case err != nil:
		return idempotency.Reply{}, err
	case notFound != nil:
		return *notFound, nil
	case auth.Status != statusApproved:
		return invalidState("the authorization is " + strings.ReplaceAll(auth.Status, "_", " ") + ", so nothing is held to capture")
	case auth.CapturedFinal:
		return invalidState("a final capture has already been made")
	case req.AmountMinor > auth.AmountMinor-auth.CapturedMinor:
		return exceeds("captures would exceed the authorized amount")
	}
	if err := q.AddMockCapture(ctx, db.AddMockCaptureParams{AmountMinor: req.AmountMinor, Final: *req.Final, LifecycleID: auth.LifecycleID}); err != nil {
		return idempotency.Reply{}, err
	}
	return mustReply(http.StatusCreated, struct {
		CaptureID    string `json:"capture_id"`
		BusinessDate string `json:"business_date"`
	}{"cap_" + uuid.NewString(), s.clock.Now().Format(time.DateOnly)}), nil
}

func (s *Server) refund(ctx context.Context, q *db.Queries, _ string, req refundRequest) (idempotency.Reply, error) {
	auth, notFound, err := s.lock(ctx, q, req.LifecycleID)
	switch {
	case err != nil:
		return idempotency.Reply{}, err
	case notFound != nil:
		return *notFound, nil
	case auth.CapturedMinor == 0:
		return invalidState("nothing has been captured to refund")
	case req.AmountMinor > auth.CapturedMinor-auth.RefundedMinor:
		return exceeds("refunds would exceed the amount captured")
	}
	if err := q.AddMockRefund(ctx, db.AddMockRefundParams{AmountMinor: req.AmountMinor, LifecycleID: auth.LifecycleID}); err != nil {
		return idempotency.Reply{}, err
	}
	return mustReply(http.StatusCreated, struct {
		RefundID     string `json:"refund_id"`
		BusinessDate string `json:"business_date"`
	}{"ref_" + uuid.NewString(), s.clock.Now().Format(time.DateOnly)}), nil
}
