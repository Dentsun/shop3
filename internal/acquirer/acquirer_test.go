package acquirer

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsCode(t *testing.T) {
	err := fmt.Errorf("authorize: %w", &Error{Code: CodeTokenRejected, Message: "spent"})
	if !IsCode(err, CodeTokenRejected) || IsCode(err, CodeNotFound) || IsCode(errors.New("x"), CodeTokenRejected) || IsCode(nil, CodeTokenRejected) {
		t.Fatal("IsCode must match only an *Error with that code, also when wrapped")
	}
}
