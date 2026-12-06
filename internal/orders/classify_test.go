package orders

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Dentsun/shop3/internal/acquirer"
)

func TestClassify_Code91IsADeclineNotUnavailable(t *testing.T) {
	// The acquirer stored the 91 under the key, so a retry replays it: only a decline moves the attempt on.
	got := classify(acquirer.AuthResult{Approved: false, ResponseCode: "91", LifecycleID: "202612050000001"}, nil)
	if got.kind != declined {
		t.Fatalf("code 91 classified as %v", got.kind)
	}
}

func TestClassify_ApprovedAndDeclined(t *testing.T) {
	if got := classify(acquirer.AuthResult{Approved: true, ResponseCode: "00"}, nil); got.kind != approved {
		t.Fatalf("%v", got.kind)
	}
	for _, code := range []string{"51", "61", "57", "62"} {
		if got := classify(acquirer.AuthResult{ResponseCode: code}, nil); got.kind != declined {
			t.Fatalf("%s: %v", code, got.kind)
		}
	}
}

func TestClassify_TransportErrorIsUnavailable(t *testing.T) {
	for _, err := range []error{
		errors.New("connection reset"),
		context.DeadlineExceeded,
		fmt.Errorf("authorize: %w", context.Canceled),
		&acquirer.Error{Code: acquirer.CodeUnavailable},
	} {
		if got := classify(acquirer.AuthResult{}, err); got.kind != unavailable {
			t.Fatalf("%v classified as %v", err, got.kind)
		}
	}
}

func TestClassify_TokenRejectedIsRefused(t *testing.T) {
	err := fmt.Errorf("authorize: %w", &acquirer.Error{Code: acquirer.CodeTokenRejected})
	if got := classify(acquirer.AuthResult{}, err); got.kind != refused {
		t.Fatalf("%v", got.kind)
	}
}

func TestClassify_OtherContractErrorsAreFaults(t *testing.T) {
	for _, code := range []string{acquirer.CodeUnauthorized, acquirer.CodeMerchantMismatch, acquirer.CodeInvalidRequest, acquirer.CodeIdempotencyConflict} {
		got := classify(acquirer.AuthResult{}, &acquirer.Error{Code: code})
		if got.kind != fault || got.code != code {
			t.Fatalf("%s: %+v", code, got)
		}
	}
}

func TestAuthKey_SessionColonAttempt(t *testing.T) {
	if got := authKey("cs_0193", 1); got != "cs_0193:1" {
		t.Fatal(got)
	}
	if authKey("cs_0193", 2) == authKey("cs_0193", 1) {
		t.Fatal("a new attempt must give a new key")
	}
}

func TestAcquirerCode(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		code   string
		counts bool
	}{
		"unavailable":       {ErrAcquirerUnavailable, acquirer.CodeUnavailable, true},
		"wrapped refusal":   {fmt.Errorf("capture order x: %w", &acquirer.Error{Code: acquirer.CodeNotFound}), acquirer.CodeNotFound, true},
		"database or other": {errors.New("connection reset"), "", false},
	} {
		if code, ok := acquirerCode(c.err); code != c.code || ok != c.counts {
			t.Errorf("%s: got %q %v", name, code, ok)
		}
	}
}
