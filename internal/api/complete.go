package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
)

// completeBody is the session plus what paying it adds.
type completeBody struct {
	CheckoutSession
	Order         *OrderRef     `json:"order,omitempty"`
	PaymentResult PaymentResult `json:"payment_result"`
}

// notReadyBody is the 409: the session, and its order once it has completed.
type notReadyBody struct {
	CheckoutSession
	Order *OrderRef `json:"order,omitempty"`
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
	case !orders.ValidToken(token):
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_payment_token",
			fmt.Sprintf("the payment token must be 1 to %d characters of text", orders.MaxTokenLength), "$.payment_data.instrument.credential.token"))
		return
	}
	if !validKey(w, p.IdempotencyKey, acpRefusals) {
		return
	}
	reply, replayed, err := c.payments.Pay(r.Context(), c.keys, caller(r), r.Method+" "+r.URL.Path, p.IdempotencyKey,
		orders.CompleteInput{SessionID: id, Token: token}, c.completeReply)
	if errors.Is(err, orders.ErrBusy) {
		slog.WarnContext(r.Context(), "complete answered busy", "error", err)
		writeACPError(w, http.StatusServiceUnavailable, Error{ // writeReply adds Retry-After to every 503
			Type: ServiceUnavailable, Code: "busy", Message: "the shop is busy; repeat the request with the same Idempotency-Key",
		})
		return
	}
	if claimed(w, r, p.IdempotencyKey, err, acpRefusals) {
		writeReply(w, reply, replayed)
	}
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
		out := notReadyBody{CheckoutSession: SessionBody(res.Session)}
		if id := res.Session.OrderID; id != nil {
			out.Order = c.orderRef(*id, res.Session.ID)
		}
		return jsonReply(http.StatusConflict, out)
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
		out.Order = c.orderRef(res.Order.ID, res.Order.CheckoutSessionID)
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

func (c *Checkout) orderRef(orderID, sessionID string) *OrderRef {
	return &OrderRef{Id: orderID, CheckoutSessionId: sessionID, PermalinkUrl: c.payments.Permalink(orderID)}
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
