// Package ratelimit is the shop's in-memory token bucket (ADR 0040). State lives in one process, so the limit holds
// for one replica only.
package ratelimit

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Dentsun/shop3/internal/clock"
)

// Limiter gives each key a bucket that holds perMinute tokens and refills at perMinute a minute.
type Limiter struct {
	clk      clock.Clock
	capacity float64
	perSec   float64

	mu      sync.Mutex
	buckets map[string]bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

// New returns a Limiter whose refill follows clk.
func New(clk clock.Clock, perMinute int) *Limiter {
	return &Limiter{clk: clk, capacity: float64(perMinute), perSec: float64(perMinute) / 60, buckets: map[string]bucket{}, swept: clk.Now()}
}

// Allow takes one token for key. When the bucket is empty it takes nothing and returns how long until a token is back.
func (l *Limiter) Allow(key string) (wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clk.Now()
	l.sweep(now)
	b, found := l.buckets[key]
	if !found {
		b = bucket{tokens: l.capacity, at: now}
	}
	b.tokens = l.refilled(b, now)
	b.at = now
	if b.tokens < 1 {
		l.buckets[key] = b
		return time.Duration(math.Ceil((1 - b.tokens) / l.perSec * float64(time.Second))), false
	}
	b.tokens--
	l.buckets[key] = b
	return 0, true
}

func (l *Limiter) refilled(b bucket, now time.Time) float64 {
	return math.Min(l.capacity, b.tokens+math.Max(0, now.Sub(b.at).Seconds())*l.perSec)
}

// sweep forgets buckets that have refilled to full, which a new bucket equals, so memory follows recent keys only.
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < time.Minute {
		return
	}
	l.swept = now
	for k, b := range l.buckets {
		if l.refilled(b, now) >= l.capacity {
			delete(l.buckets, k)
		}
	}
}

// ClientAddr is the address a request's limit is counted against. It is RemoteAddr without its port; with trustProxy
// the rightmost X-Forwarded-For entry, the one the shop's own proxy appended, takes its place when it is an address.
// An IPv6 address counts as its /64, so one network cannot spend a bucket per address.
func ClientAddr(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if vs := r.Header.Values("X-Forwarded-For"); len(vs) > 0 {
			last := vs[len(vs)-1]
			last = last[strings.LastIndexByte(last, ',')+1:]
			if a, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
				return normalize(a)
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return normalize(a)
	}
	return host
}

func normalize(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}
