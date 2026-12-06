package ids

import (
	"regexp"
	"testing"
)

func TestNew_PrefixAndThirtyTwoHexDigitsOfAUUIDv7(t *testing.T) {
	id, err := New("ord_")
	if err != nil {
		t.Fatal(err)
	}
	// the 13th hex digit is the UUID version
	if !regexp.MustCompile(`^ord_[0-9a-f]{12}7[0-9a-f]{19}$`).MatchString(id) {
		t.Fatalf("id = %q, want ord_ and 32 hex digits of a version 7 UUID", id)
	}
}

func TestNew_TwoCallsDiffer(t *testing.T) {
	a, _ := New("cs_")
	b, _ := New("cs_")
	if a == b {
		t.Fatalf("two ids are both %q", a)
	}
}
