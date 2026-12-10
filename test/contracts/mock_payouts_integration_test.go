//go:build integration

package contracts_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/routers"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

// The built-in mock pays nobody: its payout list is always empty, and it answers inside the contract.
func TestMock_PayoutsAreAnEmptyListInsideTheContract(t *testing.T) {
	g := newRig(t, dbtest.New(t), clock.NewFake(t0))
	item := g.doc.Paths.Value(payoutsPath)
	route := &routers.Route{Spec: g.doc, Path: payoutsPath, PathItem: item, Method: http.MethodGet, Operation: item.Get}
	get := func(query, bearer string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, g.prefix+payoutsPath+query, http.NoBody)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		return r
	}
	for name, c := range map[string]struct {
		query, bearer string
		skipRequest   bool
		status        int
	}{
		"a range":             {"?from=2026-12-01&to=2026-12-07", testAPIKey, false, 200},
		"one day":             {"?from=2026-12-01&to=2026-12-01", testAPIKey, false, 200},
		"no key":              {"?from=2026-12-01&to=2026-12-07", "", true, 401},
		"a wrong key":         {"?from=2026-12-01&to=2026-12-07", "wrong", true, 401},
		"no range":            {"", testAPIKey, true, 400},
		"to before from":      {"?from=2026-12-07&to=2026-12-01", testAPIKey, true, 400},
		"more than 31 days":   {"?from=2026-12-01&to=2027-01-05", testAPIKey, true, 400},
		"not a date":          {"?from=yesterday&to=2026-12-01", testAPIKey, true, 400},
		"a missing second":    {"?from=2026-12-01", testAPIKey, true, 400},
		"31 days is the edge": {"?from=2026-12-01&to=2026-12-31", testAPIKey, false, 200},
	} {
		t.Run(name, func(t *testing.T) {
			rec, err := serveChecked(g.h, route, nil, func() *http.Request { return get(c.query, c.bearer) }, c.skipRequest)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Code != c.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, c.status, rec.Body)
			}
			if c.status == 200 && rec.Body.String() != "{\"payouts\":[]}\n" {
				t.Fatalf("the mock paid someone: %s", rec.Body)
			}
		})
	}
}
