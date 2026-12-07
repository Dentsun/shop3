//go:build integration

package contracts_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

// shopOrigin is the origin the Bag page is served from in local runs; the acquirer's CORS allow-list names it.
const shopOrigin = "http://localhost:8082"

// TestAcquirerContract_BrowserTokenCall is the Bag page's card call as the browser makes it: no Authorization, the
// shop's Origin, JSON and a fresh Idempotency-Key. The mock answers it on the contract's terms and holds it to the
// same bounds network-sim does.
func TestAcquirerContract_BrowserTokenCall(t *testing.T) {
	g := newRig(t, dbtest.New(t), clock.NewFake(t0))
	browser := func(key, body string, outsideContract bool) reply {
		return g.send(t, req{path: tokensPath, key: key, body: body, bearer: "-", origin: shopOrigin, skipCheck: outsideContract})
	}
	session := g.key("cs")
	body := g.tokenBody(mock.CardApproved, session, 3500, t0.Add(4*time.Minute))
	key := g.key("tok")
	first := browser(key, body, false)
	var tok tokenReply
	first.into(t, &tok)
	if first.Status != http.StatusCreated || tok.Token == "" {
		t.Fatalf("browser token call: %d %s", first.Status, first.Body)
	}
	if again := browser(key, body, false); again.Status != http.StatusCreated || !bytes.Equal(again.Body, first.Body) {
		t.Fatalf("the same key and body gave %d %s, first %s", again.Status, again.Body, first.Body)
	}

	if other := browser(g.key("tok"), strings.Replace(body, testMerchant, "OTHERSHOP", 1), false); other.Status != http.StatusUnprocessableEntity || other.errCode(t) != "unknown_merchant" {
		t.Errorf("a wrong merchant: %d %s", other.Status, other.Body)
	}
	for name, bad := range map[string]string{
		"amount 0":             g.tokenBody(mock.CardApproved, session, 0, t0.Add(4*time.Minute)),
		"amount over the most": g.tokenBody(mock.CardApproved, session, 1_000_000_000_000, t0.Add(4*time.Minute)),
		"lowercase currency":   strings.Replace(body, `"USD"`, `"usd"`, 1),
	} {
		if r := browser(g.key("tok"), bad, true); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	for name, expires := range map[string]time.Time{"in the past": t0.Add(-time.Minute), "six minutes ahead": t0.Add(6 * time.Minute)} {
		if r := browser(g.key("tok"), g.tokenBody(mock.CardApproved, session, 3500, expires), false); r.Status != http.StatusBadRequest {
			t.Errorf("expires_at %s: %d %s", name, r.Status, r.Body)
		}
	}
}
