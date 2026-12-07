//go:build integration

package contracts_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

// Live mode points the contract suite at a running network-sim. Without liveURLEnv every test here skips, so
// `make test-int` passes with no Drizzle running.
const (
	liveURLEnv  = "SHOP3_ACQUIRER_CONTRACT_URL" // network-sim's base URL, before /v1/acquirer: http://127.0.0.1:8091
	liveCardEnv = "SHOP3_LIVE_CARD"             // a funded test card as PAN:YYMM, from `drizzlectl card issue`
	liveKeyEnv  = "SHOP3_ACQUIRER_API_KEY"      // the merchant key; network-sim's default key when unset

	defaultLiveKey = "dev-acquirer-key-not-a-secret-0000" //nolint:gosec // network-sim's public development key
	liveAmount     = 3500
)

// newLiveRig is a rig whose acquirer is the running network-sim, plus the funded card to tap. Only calls that do
// not depend on the mock's seeded cards run against it.
func newLiveRig(t *testing.T) (g *rig, card string) {
	t.Helper()
	base := os.Getenv(liveURLEnv)
	if base == "" {
		t.Skipf("%s is not set: no network-sim to test against", liveURLEnv)
	}
	card, expiry, ok := strings.Cut(os.Getenv(liveCardEnv), ":")
	if !ok || card == "" || expiry == "" {
		t.Fatalf("%s must be PAN:YYMM, a funded card from drizzlectl", liveCardEnv)
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" {
		t.Fatalf("%s is not a URL", liveURLEnv)
	}
	key := os.Getenv(liveKeyEnv)
	if key == "" {
		key = defaultLiveKey
	}
	proxy := httputil.NewSingleHostReverseProxy(target) //nolint:gosec // the target is the developer's own env var in a test
	g = &rig{doc: loadAcquirerContract(t), h: proxy, clk: clock.System{}, apiKey: key, expiry: expiry, nonce: strconv.FormatInt(time.Now().UnixNano(), 36) + "-"}
	liveWarm.Lock()
	defer liveWarm.Unlock()
	if !liveWarmed {
		g.waitUntilIssuerKnowsCard(t, card)
		liveWarmed = true // set only on success, so a failed warm-up is retried rather than skipped by later tests
	}
	return g, card
}

var (
	liveWarm   sync.Mutex
	liveWarmed bool
)

// waitUntilIssuerKnowsCard taps the card until the issuer stops answering 14: a card just issued reaches the policy
// service through Kafka, so its first taps can be declined. An approval is reversed so it holds no funds.
func (g *rig) waitUntilIssuerKnowsCard(t *testing.T, card string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		session := g.key("warm")
		r := g.authorize(t, g.key("auth"), g.newToken(t, card, session, liveAmount), session, liveAmount)
		if r.Status != http.StatusOK {
			t.Fatalf("warm-up authorize: %d %s", r.Status, r.Body)
		}
		var a authReply
		r.into(t, &a)
		if a.ResponseCode != "14" {
			if a.Approved {
				g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(a.LifecycleID)})
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the issuer still does not know the card after two minutes")
		}
		time.Sleep(2 * time.Second)
	}
}

// liveApproved authorizes amount on the funded card and returns the lifecycle ID.
func (g *rig) liveApproved(t *testing.T, card string, amount int64) string {
	t.Helper()
	session := g.key("cs")
	r := g.authorize(t, g.key("auth"), g.newToken(t, card, session, amount), session, amount)
	var a authReply
	r.into(t, &a)
	if r.Status != http.StatusOK || !a.Approved || a.LifecycleID == "" {
		t.Fatalf("authorize on the funded card: %d %s", r.Status, r.Body)
	}
	return a.LifecycleID
}

func TestLiveAcquirer_AuthorizeReplaysUnderOneKeyAndSpendsTheToken(t *testing.T) {
	g, card := newLiveRig(t)
	session, key := g.key("cs"), g.key("auth")
	token := g.newToken(t, card, session, liveAmount)

	first := g.authorize(t, key, token, session, liveAmount)
	var a authReply
	first.into(t, &a)
	if first.Status != http.StatusOK || !a.Approved || a.ApprovalCode == "" || a.LifecycleID == "" {
		t.Fatalf("first authorization: %d %s", first.Status, first.Body)
	}
	if again := g.authorize(t, key, token, session, liveAmount); again.Status != http.StatusOK || string(again.Body) != string(first.Body) {
		t.Fatalf("same key did not replay: %d %s, first %s", again.Status, again.Body, first.Body)
	}
	if spent := g.authorize(t, g.key("auth"), token, session, liveAmount); spent.Status != http.StatusUnprocessableEntity || spent.errCode(t) != acquirer.CodeTokenRejected {
		t.Fatalf("a spent token under a new key: %d %s", spent.Status, spent.Body)
	}
	g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(a.LifecycleID)})
}

// The shop sends the order ID as the key of a capture, a refund and a reversal alike; network-sim scopes a key to the
// operation, so none of them may answer 409 idempotency_conflict.
func TestLiveAcquirer_OneKeyServesCaptureThenRefund(t *testing.T) {
	g, card := newLiveRig(t)
	lifecycle := g.liveApproved(t, card, liveAmount)
	orderKey := g.key("ord")

	capture := g.send(t, req{path: capturePath, key: orderKey, body: captureBody(lifecycle, liveAmount, true)})
	var c struct {
		CaptureID    string `json:"capture_id"`
		BusinessDate string `json:"business_date"`
	}
	capture.into(t, &c)
	if capture.Status != http.StatusCreated || c.CaptureID == "" || c.BusinessDate == "" {
		t.Fatalf("capture: %d %s", capture.Status, capture.Body)
	}
	if again := g.send(t, req{path: capturePath, key: orderKey, body: captureBody(lifecycle, liveAmount, true)}); again.Status != http.StatusCreated || string(again.Body) != string(capture.Body) {
		t.Fatalf("a repeated capture did not replay: %d %s, first %s", again.Status, again.Body, capture.Body)
	}

	refund := g.send(t, req{path: refundPath, key: orderKey, body: refundBody(lifecycle, liveAmount)})
	var r struct {
		RefundID string `json:"refund_id"`
	}
	refund.into(t, &r)
	if refund.Status != http.StatusCreated || r.RefundID == "" || r.RefundID == c.CaptureID {
		t.Fatalf("a refund under the capture's key: %d %s", refund.Status, refund.Body)
	}
	if again := g.send(t, req{path: refundPath, key: orderKey, body: refundBody(lifecycle, liveAmount)}); again.Status != http.StatusCreated || string(again.Body) != string(refund.Body) {
		t.Fatalf("a repeated refund did not replay: %d %s, first %s", again.Status, again.Body, refund.Body)
	}
}

func TestLiveAcquirer_ReverseBeforeCaptureThenCaptureIsRefused(t *testing.T) {
	g, card := newLiveRig(t)
	lifecycle := g.liveApproved(t, card, liveAmount)
	orderKey := g.key("ord")

	reversed := g.send(t, req{path: reversePath, key: orderKey, body: lifecycleBody(lifecycle)})
	if reversed.Status != http.StatusOK {
		t.Fatalf("reversal: %d %s", reversed.Status, reversed.Body)
	}
	if capture := g.send(t, req{path: capturePath, key: orderKey, body: captureBody(lifecycle, liveAmount, true)}); capture.Status != http.StatusConflict || capture.errCode(t) != acquirer.CodeInvalidState {
		t.Fatalf("capture after a reversal: %d %s", capture.Status, capture.Body)
	}
}

func TestLiveAcquirer_UnknownLifecycleIsNotFound(t *testing.T) {
	g, _ := newLiveRig(t)
	const unknown = "999999999999999"
	for _, r := range []req{
		{path: reversePath, body: lifecycleBody(unknown)},
		{path: capturePath, body: captureBody(unknown, liveAmount, true)},
		{path: refundPath, body: refundBody(unknown, liveAmount)},
	} {
		r.key = g.key("miss")
		if got := g.send(t, r); got.Status != http.StatusNotFound || got.errCode(t) != acquirer.CodeNotFound {
			t.Fatalf("%s on an unknown lifecycle: %d %s", r.path, got.Status, got.Body)
		}
	}
}

func TestLiveAcquirer_WrongKeyIsUnauthorized(t *testing.T) {
	g, card := newLiveRig(t)
	lifecycle := g.liveApproved(t, card, liveAmount)
	got := g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(lifecycle), bearer: "not-the-merchant-key"})
	if got.Status != http.StatusUnauthorized || got.errCode(t) != acquirer.CodeUnauthorized {
		t.Fatalf("a wrong key: %d %s", got.Status, got.Body)
	}
	g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(lifecycle)})
}

// TestNetworksim_CheckoutApproved is one card checkout through the shop's own routes and adapter: the session is
// created, the card becomes a token at network-sim, complete authorizes it there, and the order exists.
func TestNetworksim_CheckoutApproved(t *testing.T) {
	g, card := newLiveRig(t)
	pool := dbtest.New(t)
	adapter := acquirer.NewHTTP("network-sim", os.Getenv(liveURLEnv), g.apiKey, &http.Client{Timeout: 10 * time.Second})
	h, _ := newShopStackOn(t, pool, clock.NewFake(time.Now()), []string{shopAPIKey}, adapter)
	c := newShopClient(t, h, g)

	id := c.create(oneTee)
	token := g.newToken(t, card, id, liveAmount)
	rec := c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+id+"/complete", g.key("complete"), completeBody(token)))

	orderID := jsonField(t, rec.Body.Bytes(), "order.id")
	if n := count(t, pool, "select count(*) from orders where id = $1 and checkout_session_id = $2", orderID, id); n != 1 {
		t.Fatalf("order %q for session %s: %d rows, want 1", orderID, id, n)
	}
	if n := count(t, pool, "select count(*) from checkout_sessions where id = $1 and payment_provider = 'network-sim'", id); n != 1 {
		t.Fatalf("session %s does not name network-sim as its provider", id)
	}
}

// orderRig pays card orders through a shop stack's complete route and moves them with the admin ship and refund
// routes, the way an operator does. It does not wait for the reconciler: the stack's clock is a fake one, so a ship
// is sent by hand.
type orderRig struct {
	t    *testing.T
	g    *rig
	h    http.Handler
	pool *pgxpool.Pool
	c    *shopClient
}

func newOrderRig(t *testing.T, g *rig, h http.Handler, pool *pgxpool.Pool) *orderRig {
	t.Helper()
	return &orderRig{t: t, g: g, h: h, pool: pool, c: newShopClient(t, h, g)}
}

// newLiveOrderRig is an orderRig on the shop's own adapter wired to the running network-sim, with a database of its own.
func newLiveOrderRig(t *testing.T, g *rig) *orderRig {
	t.Helper()
	pool := dbtest.New(t)
	adapter := acquirer.NewHTTP("network-sim", os.Getenv(liveURLEnv), g.apiKey, &http.Client{Timeout: 10 * time.Second})
	h, _ := newShopStackOn(t, pool, clock.NewFake(time.Now()), []string{shopAPIKey}, adapter)
	return newOrderRig(t, g, h, pool)
}

// pay completes one tee order on the card and returns the order ID and the lifecycle the acquirer authorized it under.
func (s *orderRig) pay(card string) (orderID, lifecycle string) {
	s.t.Helper()
	id := s.c.create(oneTee)
	token := s.g.newToken(s.t, card, id, liveAmount)
	rec := s.c.expect(http.StatusOK, s.c.call(false, "POST", "/checkout_sessions/"+id+"/complete", s.g.key("complete"), completeBody(token)))
	orderID = jsonField(s.t, rec.Body.Bytes(), "order.id")
	if err := s.pool.QueryRow(s.t.Context(), "select lifecycle_id from orders where id = $1", orderID).Scan(&lifecycle); err != nil || lifecycle == "" {
		s.t.Fatalf("order %q has no lifecycle: %v", orderID, err)
	}
	return orderID, lifecycle
}

// step sends the admin ship or refund route for the order, which must answer 200 with the order in wantStatus.
func (s *orderRig) step(action, orderID, wantStatus string) {
	s.t.Helper()
	r := httptest.NewRequestWithContext(s.t.Context(), "POST", "/v1/orders/"+orderID+"/"+action, strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+shopAdminKey)
	r.Header.Set("Idempotency-Key", s.g.key(action))
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)
	if got := jsonField(s.t, rec.Body.Bytes(), "status"); rec.Code != http.StatusOK || got != wantStatus {
		s.t.Fatalf("%s order %s: %d, status %q, want 200 and %q: %s", action, orderID, rec.Code, got, wantStatus, rec.Body)
	}
}

// closeLiveDay closes network-sim's open business date with `drizzlectl close-day` (DRIZZLECTL names the binary) and
// returns that date. close-day cuts the date's clearing file, has pour close it, and waits for the batch to leave
// computing; it exits non-zero when the batch is blocked, which fails the test. It prints no card number.
func closeLiveDay(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("DRIZZLECTL")
	if bin == "" {
		bin = "drizzlectl"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		t.Fatalf("%s is set but %q is not an executable: set DRIZZLECTL to a drizzlectl built from the Drizzle tip", liveURLEnv, bin)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "close-day") //nolint:gosec // the binary is the developer's own DRIZZLECTL
	cmd.Env = append(os.Environ(), "DRIZZLE_NETWORK_SIM_URL="+os.Getenv(liveURLEnv))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("drizzlectl close-day: %v\n%s", err, out)
	}
	date, status, err := parseCloseDay(string(out))
	if err != nil || status == "blocked" {
		t.Fatalf("drizzlectl close-day: status %q, %v\n%s", status, err, out)
	}
	return date
}

// requireCleared reads the clearing file network-sim cut for date and requires the lifecycle on it purchases times as
// a purchase and refunds times as a refund. The file is never logged: its records carry card numbers.
func requireCleared(t *testing.T, date, lifecycle string, purchases, refunds int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, os.Getenv(liveURLEnv)+"/v1/clearing-files/"+date, http.NoBody) //nolint:gosec // the URL is the developer's own env var in a test
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req) //nolint:gosec // the URL is the developer's own env var in a test
	if err != nil {
		t.Fatalf("clearing file of %s: %v", date, err)
	}
	defer func() { _ = resp.Body.Close() }()
	file, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("clearing file of %s: status %d, %v", date, resp.StatusCode, err)
	}
	kinds, err := clearingKindsOf(file, lifecycle)
	if err != nil {
		t.Fatalf("clearing file of %s: %v", date, err)
	}
	if kinds["purchase"] != purchases || kinds["refund"] != refunds {
		t.Fatalf("lifecycle %s on %s: %d purchases and %d refunds, want %d and %d", lifecycle, date, kinds["purchase"], kinds["refund"], purchases, refunds)
	}
}

// TestLive_CaptureClearsOnClose ships a card order, closes the day, and finds the capture once in that day's clearing
// file. Pour's own ListClearingRecords is gRPC and the shop has no client, so the proof is two facts together: the
// close ended in a status other than blocked, which a batch reaches only once pour has posted its records (a card it
// does not know blocks it), and the order's lifecycle is on the file exactly once.
func TestLive_CaptureClearsOnClose(t *testing.T) {
	g, card := newLiveRig(t)
	shop := newLiveOrderRig(t, g)
	orderID, lifecycle := shop.pay(card)

	shop.step("ship", orderID, "shipped")
	shop.step("ship", orderID, "shipped") // a second ship, under a new key, must not capture again
	date := closeLiveDay(t)

	requireCleared(t, date, lifecycle, 1, 0)
}

// TestLive_RefundClearsOnNextClose ships and closes, then refunds and closes again. network-sim queues a record on the
// open date, so a refund sent before the first close would land in the capture's file; sent after it, the refund is on
// the next date's file once, and the purchase is not repeated there.
func TestLive_RefundClearsOnNextClose(t *testing.T) {
	g, card := newLiveRig(t)
	shop := newLiveOrderRig(t, g)
	orderID, lifecycle := shop.pay(card)

	shop.step("ship", orderID, "shipped")
	captured := closeLiveDay(t)
	requireCleared(t, captured, lifecycle, 1, 0)

	shop.step("refund", orderID, "refunded")
	shop.step("refund", orderID, "refunded") // a second refund, under a new key, must not refund again
	refunded := closeLiveDay(t)
	if refunded <= captured {
		t.Fatalf("the refund closed on %s, not after the capture's %s", refunded, captured)
	}
	requireCleared(t, refunded, lifecycle, 0, 1)
	requireCleared(t, captured, lifecycle, 1, 0)
}
