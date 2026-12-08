package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/clock"
)

func TestLimiter_FiftyConcurrentAtCapTwenty_ExactlyTwentyPass(t *testing.T) {
	l := New(clock.NewFake(time.Unix(1_000, 0)), 20)
	var passed atomic.Int64
	done := make(chan struct{})
	for range 50 {
		go func() {
			if _, ok := l.Allow("k"); ok {
				passed.Add(1)
			}
			done <- struct{}{}
		}()
	}
	for range 50 {
		<-done
	}
	if got := passed.Load(); got != 20 {
		t.Fatalf("%d passed, want exactly 20", got)
	}
}

func TestLimiter_RefillsWithTheClock(t *testing.T) {
	clk := clock.NewFake(time.Unix(1_000, 0))
	l := New(clk, 60) // one token a second
	for range 60 {
		if _, ok := l.Allow("k"); !ok {
			t.Fatal("refused inside the burst")
		}
	}
	wait, ok := l.Allow("k")
	if ok || wait != time.Second {
		t.Fatalf("61st: ok=%v wait=%v, want refused with a 1s wait", ok, wait)
	}
	clk.Advance(1500 * time.Millisecond)
	if _, ok := l.Allow("k"); !ok {
		t.Fatal("refused after a token refilled")
	}
	if _, ok := l.Allow("k"); ok {
		t.Fatal("a half token let a second request through")
	}
	if _, ok := l.Allow("other"); !ok {
		t.Fatal("another key shares the bucket")
	}
}

func TestLimiter_ForgetsRefilledBuckets(t *testing.T) {
	clk := clock.NewFake(time.Unix(1_000, 0))
	l := New(clk, 60)
	l.Allow("a")
	l.Allow("b")
	clk.Advance(2 * time.Minute)
	l.Allow("c")
	if n := len(l.buckets); n != 1 {
		t.Fatalf("%d buckets kept after a full refill, want only the live one", n)
	}
}

func TestClientAddr(t *testing.T) {
	tests := []struct {
		name, remote string
		xff          []string
		trust        bool
		want         string
	}{
		{"remote address without its port", "192.0.2.1:1234", nil, false, "192.0.2.1"},
		{"forwarded header ignored unless trusted", "192.0.2.1:1234", []string{"198.51.100.7"}, false, "192.0.2.1"},
		{"rightmost entry when trusted", "192.0.2.1:1234", []string{"203.0.113.9, 198.51.100.7"}, true, "198.51.100.7"},
		{"last header line wins", "192.0.2.1:1234", []string{"203.0.113.9", "198.51.100.7"}, true, "198.51.100.7"},
		{"trusted but no header", "192.0.2.1:1234", nil, true, "192.0.2.1"},
		{"trusted but unreadable header", "192.0.2.1:1234", []string{"not-an-address"}, true, "192.0.2.1"},
		{"ipv6 is one bucket per /64", "[2001:db8:1:2:3:4:5:6]:80", nil, false, "2001:db8:1:2::/64"},
		{"ipv4 in ipv6 form", "[::ffff:192.0.2.1]:80", nil, false, "192.0.2.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := ClientAddr(r, tc.trust); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
