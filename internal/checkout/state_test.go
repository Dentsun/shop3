package checkout

import (
	"errors"
	"testing"
	"time"
)

func TestState_Transitions(t *testing.T) {
	tests := []struct {
		from    Status
		event   Event
		want    Status
		wantErr error
	}{
		{New, ItemsReady, ReadyForPayment, nil},
		{New, ItemsNotReady, NotReadyForPayment, nil},
		{NotReadyForPayment, ItemsReady, ReadyForPayment, nil},
		{NotReadyForPayment, ItemsNotReady, NotReadyForPayment, nil},
		{ReadyForPayment, ItemsReady, ReadyForPayment, nil},
		{ReadyForPayment, ItemsNotReady, NotReadyForPayment, nil},
		{ReadyForPayment, Approve, Completed, nil},
		{ReadyForPayment, Decline, ReadyForPayment, nil},
		{NotReadyForPayment, Approve, "", ErrNotOpen},
		{NotReadyForPayment, Decline, "", ErrNotOpen},
		{ReadyForPayment, Cancel, Canceled, nil},
		{NotReadyForPayment, Cancel, Canceled, nil},
		{Canceled, Cancel, Canceled, nil},
		{Completed, Cancel, "", ErrNotCancelable},
		{Canceled, ItemsReady, "", ErrNotOpen},
		{Canceled, ItemsNotReady, "", ErrNotOpen},
		{Canceled, Approve, "", ErrNotOpen},
		{Completed, ItemsReady, "", ErrNotOpen},
		{Completed, ItemsNotReady, "", ErrNotOpen},
		{Completed, Approve, "", ErrNotOpen},
		{Completed, Decline, "", ErrNotOpen},
		{New, Cancel, "", ErrNotOpen},
		{New, Approve, "", ErrNotOpen},
	}
	for _, tc := range tests {
		got, err := Next(tc.from, tc.event)
		if got != tc.want || !errors.Is(err, tc.wantErr) {
			t.Errorf("Next(%q, %q) = %q, %v; want %q, %v", tc.from, tc.event, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestEffectiveStatus_ExpiredReadsCanceled(t *testing.T) {
	expires := time.Date(2026, 12, 5, 12, 15, 0, 0, time.UTC)
	tests := []struct {
		name   string
		stored Status
		now    time.Time
		want   Status
	}{
		{"before expiry", ReadyForPayment, expires.Add(-time.Microsecond), ReadyForPayment},
		{"at expiry", ReadyForPayment, expires, Canceled},
		{"after expiry, not ready", NotReadyForPayment, expires.Add(time.Hour), Canceled},
		{"completed never expires", Completed, expires.Add(time.Hour), Completed},
		{"canceled stays canceled", Canceled, expires.Add(-time.Hour), Canceled},
	}
	for _, tc := range tests {
		if got := EffectiveStatus(tc.stored, expires, tc.now); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
