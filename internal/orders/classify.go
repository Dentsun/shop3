package orders

import (
	"errors"
	"fmt"

	"github.com/Dentsun/shop3/internal/acquirer"
)

type outcomeKind int

const (
	approved    outcomeKind = iota // the issuer said yes
	declined                       // the issuer said no, code 91 (no answer) included: the acquirer stored it under the key
	refused                        // the acquirer would not take the token
	unavailable                    // no answer from the acquirer: nothing is known, so a repeat is safe
	fault                          // the acquirer refused for a reason a retry cannot fix, such as a wrong merchant key
)

type outcome struct {
	kind   outcomeKind
	result acquirer.AuthResult
	code   string // the contract's error code, for a fault
}

// classify maps what Authorize returned to what the shop does about it.
func classify(res acquirer.AuthResult, err error) outcome {
	var refusal *acquirer.Error
	switch {
	case err == nil && res.Approved:
		return outcome{kind: approved, result: res}
	case err == nil:
		return outcome{kind: declined, result: res}
	case !errors.As(err, &refusal), refusal.Code == acquirer.CodeUnavailable:
		return outcome{kind: unavailable}
	case refusal.Code == acquirer.CodeTokenRejected:
		return outcome{kind: refused}
	}
	return outcome{kind: fault, code: refusal.Code}
}

// authKey is the dedupe key sent with an authorization: repeats of one attempt dedupe at the acquirer, and a new
// attempt after a decline gets a fresh authorization (ADR 0007).
func authKey(sessionID string, attempt int) string { return fmt.Sprintf("%s:%d", sessionID, attempt) }

// acquirerCode names the acquirer failure in err, if it is one. Only these count toward the retry cap (ADR 0030):
// a database error or anything else says nothing about the acquirer.
func acquirerCode(err error) (code string, ok bool) {
	var refusal *acquirer.Error
	switch {
	case errors.Is(err, ErrAcquirerUnavailable):
		return acquirer.CodeUnavailable, true
	case errors.As(err, &refusal):
		return refusal.Code, true
	}
	return "", false
}
