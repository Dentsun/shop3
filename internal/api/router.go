// Package api serves the shop's HTTP routes.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// Pinger reports whether the database answers; *pgxpool.Pool satisfies it.
type Pinger interface {
	Ping(context.Context) error
}

const readyTimeout = 2 * time.Second

// NewRouter returns the shop's handler. A nil checkout leaves the /checkout_sessions routes out, a nil orders the
// /v1/orders routes, a nil acquirer /mock-acquirer, a nil merchant /v1/merchant, a nil mcp /mcp and a nil nfts
// /v1/nfts. Extra middleware wraps every route.
func NewRouter(db Pinger, products Catalog, checkout *Checkout, orders *Orders, acquirer http.Handler, merchant *Merchant, mcp http.Handler, nfts *NFTs,
	middleware ...func(http.Handler) http.Handler) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware...)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, http.StatusOK, "ok")
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), readyTimeout)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			slog.ErrorContext(req.Context(), "readiness check failed", "error", err)
			writeStatus(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		writeStatus(w, http.StatusOK, "ok")
	})
	mountProducts(r, products)
	if checkout != nil {
		checkout.mount(r)
	}
	if orders != nil {
		orders.mount(r)
	}
	if acquirer != nil {
		r.Mount("/mock-acquirer", acquirer)
	}
	if merchant != nil {
		merchant.mount(r)
	}
	if mcp != nil {
		r.Handle("/mcp", mcp)
	}
	if nfts != nil {
		nfts.mount(r)
	}
	return r
}

func writeStatus(w http.ResponseWriter, code int, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(`{"status":"` + status + `"}` + "\n"))
}
