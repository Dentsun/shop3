// Package checkout holds checkout sessions: pricing from the catalog, totals, the state machine and storage.
// The REST handlers and the MCP tools both call it.
package checkout

import (
	"errors"
	"time"
)

// Status is a session's state. ACP names the values.
type Status string

// Session states. New is a session that does not exist yet.
const (
	New                Status = ""
	NotReadyForPayment Status = "not_ready_for_payment"
	ReadyForPayment    Status = "ready_for_payment"
	Completed          Status = "completed"
	Canceled           Status = "canceled"
)

// Event is something that can happen to a session.
type Event string

// Session events. Approve and Decline are sent by the payment step.
const (
	ItemsReady    Event = "items_ready"
	ItemsNotReady Event = "items_not_ready"
	Approve       Event = "approve"
	Decline       Event = "decline"
	Cancel        Event = "cancel"
)

var (
	// ErrNotOpen means the event does not apply to a session in this state.
	ErrNotOpen = errors.New("session is not open")
	// ErrNotCancelable means the session has completed.
	ErrNotCancelable = errors.New("session is completed and cannot be canceled")
)

// Next returns the state after an event. Expiry is not an event: it is worked out at read time, so callers pass
// the EffectiveStatus, not the stored one.
func Next(from Status, ev Event) (Status, error) {
	switch {
	case ev == Cancel && from == Completed:
		return "", ErrNotCancelable
	case ev == Cancel && from != New:
		return Canceled, nil // canceling a canceled session is not an error
	case from == New && ev == ItemsReady:
		return ReadyForPayment, nil
	case from == New && ev == ItemsNotReady:
		return NotReadyForPayment, nil
	case from != ReadyForPayment && from != NotReadyForPayment:
		return "", ErrNotOpen
	case ev == ItemsReady:
		return ReadyForPayment, nil
	case ev == ItemsNotReady:
		return NotReadyForPayment, nil
	case from == ReadyForPayment && ev == Approve:
		return Completed, nil
	case from == ReadyForPayment && ev == Decline:
		return ReadyForPayment, nil
	}
	return "", ErrNotOpen
}

// EffectiveStatus is the stored status as seen at now: a session that is not completed and has reached
// expires_at reads canceled. The row is not rewritten. Every caller, including the payment step under its row
// lock, must use this one function.
func EffectiveStatus(stored Status, expiresAt, now time.Time) Status {
	if stored != Completed && !now.Before(expiresAt) {
		return Canceled
	}
	return stored
}
