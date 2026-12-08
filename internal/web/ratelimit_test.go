package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/ratelimit"
)

// limitedHandler is the pages with a session cap, an address cap and the clock the buckets refill on. Sessions,
// Payments and Keys are nil, so a request that got past the limit and touched the database would panic.
func limitedHandler(sessionCap, addressCap int, trustProxy bool) (http.Handler, *clock.Fake) {
	clk := clock.NewFake(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") })
	return New(Deps{
		API: api, Catalog: fixture(), PageKey: []byte(testPageKey), Clock: clk, TrustProxy: trustProxy,
		SessionLimit: ratelimit.New(clk, sessionCap), AddressLimit: ratelimit.New(clk, addressCap),
	}), clk
}

// emptyPost is a same-origin POST /bag with a signed cookie and no form key: the handler answers 400 before it reads
// the database, so only the limiter decides between 400 and 429.
func emptyPost(h http.Handler, c *http.Cookie, remote string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/bag", strings.NewReader(url.Values{}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(c)
	r.RemoteAddr = remote
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func cookieFor(id string) *http.Cookie {
	return Deps{PageKey: []byte(testPageKey)}.pageCookie("ps_" + id)
}

func TestRateLimit_PageSession_429WithRetryAfter(t *testing.T) {
	h, clk := limitedHandler(3, 1000, false)
	mine, theirs := cookieFor(strings.Repeat("a", 32)), cookieFor(strings.Repeat("b", 32))
	for i := range 3 {
		if rec := emptyPost(h, mine, "192.0.2.1:1"); rec.Code != http.StatusBadRequest {
			t.Fatalf("request %d: %d, want 400 from the form check", i+1, rec.Code)
		}
	}
	rec := emptyPost(h, mine, "192.0.2.1:1")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "20" {
		t.Fatalf("4th: %d, Retry-After %q, want 429 and 20", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), testPageKey) {
		t.Fatalf("the 429 sets a cookie, is cacheable or echoes a key: %v %s", rec.Header(), rec.Body)
	}
	if rec := emptyPost(h, theirs, "192.0.2.1:1"); rec.Code != http.StatusBadRequest {
		t.Fatalf("another session from the same address: %d, want 400", rec.Code)
	}
	for _, path := range []string{"/bag/quote"} { // the same bucket covers the quote
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(mine)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code != http.StatusTooManyRequests {
			t.Fatalf("GET %s: %d, want 429", path, out.Code)
		}
	}
	clk.Advance(20 * time.Second)
	if rec := emptyPost(h, mine, "192.0.2.1:1"); rec.Code != http.StatusBadRequest {
		t.Fatalf("after the wait: %d, want 400", rec.Code)
	}
}

func TestRateLimit_OnlyTheFourRoutes(t *testing.T) {
	h, _ := limitedHandler(1, 1, false)
	for range 3 {
		for _, path := range []string{"/bag", "/shop", "/products/tee-black-m", "/static/style.css", "/v1/merchant"} {
			if rec, _ := get(t, h, path); rec.Code == http.StatusTooManyRequests {
				t.Fatalf("GET %s was limited", path)
			}
		}
	}
	if rec, _ := get(t, h, "/bag/quote"); rec.Code != http.StatusConflict {
		t.Fatalf("first quote: %d, want 409", rec.Code)
	}
	if rec, _ := get(t, h, "/bag/quote"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second quote: %d, want 429", rec.Code)
	}
}

func TestRateLimit_Concurrent_NeverExceedsCap(t *testing.T) {
	h, _ := limitedHandler(1000, 20, false)
	var limited, passed atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bag/quote", nil))
			if rec.Code == http.StatusTooManyRequests {
				limited.Add(1)
			} else {
				passed.Add(1)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 20 || limited.Load() != 30 {
		t.Fatalf("%d passed and %d limited, want 20 and 30", passed.Load(), limited.Load())
	}
}

func TestRateLimit_IgnoresForwardedForUnlessTrusted(t *testing.T) {
	forwarded := func(h http.Handler, ip string) int {
		r := httptest.NewRequest(http.MethodPost, "/bag", strings.NewReader(""))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Forwarded-For", "203.0.113.50, "+ip)
		r.RemoteAddr = "192.0.2.1:9"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	untrusted, _ := limitedHandler(1000, 2, false)
	forwarded(untrusted, "198.51.100.1")
	forwarded(untrusted, "198.51.100.2")
	if got := forwarded(untrusted, "198.51.100.3"); got != http.StatusTooManyRequests {
		t.Fatalf("untrusted: a spoofed header gave a new bucket: %d", got)
	}
	trusted, _ := limitedHandler(1000, 2, true)
	forwarded(trusted, "198.51.100.1")
	forwarded(trusted, "198.51.100.1")
	if got := forwarded(trusted, "198.51.100.1"); got != http.StatusTooManyRequests {
		t.Fatalf("trusted: the third request from one client: %d, want 429", got)
	}
	if got := forwarded(trusted, "198.51.100.2"); got == http.StatusTooManyRequests {
		t.Fatal("trusted: another client shares the proxy's bucket")
	}
}
