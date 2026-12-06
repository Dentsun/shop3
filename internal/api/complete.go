package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
)

const maxTokenLength = 512

// completeBody is the session plus what paying it adds.
type completeBody struct {
	CheckoutSession
	Order         *OrderRef     `json:"order,omitempty"`
	PaymentResult PaymentResult `json:"payment_result"`
}

// CompleteCheckoutSession implements ServerInterface.
func (c *Checkout) CompleteCheckoutSession(w http.ResponseWriter, r *http.Request, id CheckoutSessionID, p CompleteCheckoutSessionParams) {
	if !validSessionID(w, id) {
		return
	}
	body, ok := readBody(w, r, acpRefusals)
	if !ok {
		return
	}
	var req CheckoutSessionCompleteRequest
	if !decode(w, body, &req) {
		return
	}
	token := req.PaymentData.Instrument.Credential.Token
	switch {
	case req.PaymentData.HandlerId != handlerID:
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_payment_handler",
			"payment_data.handler_id must be "+handlerID, "$.payment_data.handler_id"))
		return
	case token == "" || len(token) > maxTokenLength || !utf8.ValidString(token) || strings.ContainsRune(token, 0):
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_payment_token",
			fmt.Sprintf("the payment token must be 1 to %d characters of text", maxTokenLength), "$.payment_data.instrument.credential.token"))
		return
	}
	if !validKey(w, p.IdempotencyKey, acpRefusals) {
		return
	}
	// A slot at the gate first: a payment holds a connection and then waits on the acquirer, which may need another.
	release, err := c.payments.Admit(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer release()
	runOnce(w, r, c.keys, caller(r), p.IdempotencyKey, c.payments.Fingerprint(req.PaymentData.HandlerId, token),
		func(tx pgx.Tx) (idempotency.Reply, error) {
			res, err := c.payments.Complete(r.Context(), tx, orders.CompleteInput{SessionID: id, Token: token})
			return c.completeReply(res, err)
		}, acpRefusals)
}

// completeReply turns the outcome into a reply. Only the 200 is stored: a 409 and a 503 roll the claim back.
func (c *Checkout) completeReply(res orders.Result, err error) (idempotency.Reply, error) {
	switch {
	case errors.Is(err, checkout.ErrNotFound):
		return sessionReply(0, checkout.Session{}, err)
	case err != nil:
		return idempotency.Reply{}, err
	}
	switch res.Outcome {
	case orders.NotReady:
		return jsonReply(http.StatusConflict, SessionBody(res.Session))
	case orders.Unavailable:
		return jsonReply(http.StatusServiceUnavailable, Error{
			Type: ServiceUnavailable, Code: "acquirer_unavailable", Message: "the card acquirer did not answer; repeat the request with the same Idempotency-Key",
		})
	}
	out := completeBody{CheckoutSession: SessionBody(res.Session)}
	pr := res.Payment
	out.PaymentResult.Approved = pr.Approved
	out.PaymentResult.ResponseCode = optional(pr.ResponseCode)
	out.PaymentResult.ApprovalCode = optional(pr.ApprovalCode)
	out.PaymentResult.LifecycleId = optional(pr.LifecycleID)
	if pr.TokenRejected {
		rejected := TokenRejected
		out.PaymentResult.Error = &rejected
	}
	if res.Order != nil {
		out.Order = &OrderRef{Id: res.Order.ID, CheckoutSessionId: res.Order.CheckoutSessionID, PermalinkUrl: c.payments.Permalink(res.Order.ID)}
	}
	if pr.Reversed {
		out.Messages = append(out.Messages, MessageError{
			Type: MessageErrorTypeError, Code: MessageErrorCodePaymentDeclined, ContentType: Plain,
			Content: "the session changed after the card was charged, so the charge was released; pay again with a new token",
		})
	}
	if res.Outcome == orders.Declined {
		out.Messages = append(out.Messages, MessageError{
			Type: MessageErrorTypeError, Code: MessageErrorCodePaymentDeclined, ContentType: Plain,
			Content: "the card was declined (response code " + pr.ResponseCode + "); pay again with a new token",
		})
	}
	return jsonReply(http.StatusOK, out)
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
