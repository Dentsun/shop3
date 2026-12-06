package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
)

const adminCaller = "admin"

var shopRefusals = refusals{
	refuse: func(w http.ResponseWriter, status int, code, message string) { writeError(w, status, code, message) },
	fail: func(w http.ResponseWriter, r *http.Request, err error) {
		slog.ErrorContext(r.Context(), "order request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "the shop could not answer; try again")
	},
}

// Orders serves the /v1/orders routes.
type Orders struct {
	orders *orders.Service
	db     *pgxpool.Pool
	keys   *idempotency.Store
	admin  adminKey
	faults *Faults // the /v1/faults routes, when WithFaults set them
}

// NewOrders returns the order handlers. With an empty adminKey the ship and refund routes answer 401 to everyone.
func NewOrders(svc *orders.Service, pool *pgxpool.Pool, adminKey string) *Orders {
	return &Orders{orders: svc, db: pool, keys: idempotency.New(pool), admin: newAdminKey(adminKey)}
}

// WithFaults serves GET and PUT /v1/faults on the same router as the order routes, with the same admin key and
// idempotency store. Without it the routes are not mounted.
func (o *Orders) WithFaults(sw *faults.Switches) *Orders {
	if sw != nil {
		o.faults = &Faults{switches: sw, keys: o.keys, admin: o.admin}
	}
	return o
}

type orderItemJSON struct {
	ProductID       string `json:"product_id"`
	Name            string `json:"name"`
	Quantity        int    `json:"quantity"`
	UnitAmountMinor *int64 `json:"unit_amount_minor,omitempty"` // goods, in cents
	UnitAmountBase  *int64 `json:"unit_amount_base,omitempty"`  // NFTs, in USDC base units
}

// OrderJSON is the order body REST and MCP both return. A goods order has the session, currency and minor total;
// an NFT order has instead the base-unit total, where the token goes, the token ID (a decimal string, set once
// the mint is confirmed) and both transaction hashes.
type OrderJSON struct {
	ID                string          `json:"id"`
	Kind              string          `json:"kind"`
	CheckoutSessionID string          `json:"checkout_session_id,omitempty"`
	Status            string          `json:"status"`
	Currency          string          `json:"currency,omitempty"`
	Items             []orderItemJSON `json:"items"`
	TotalMinor        *int64          `json:"total_minor,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	ShippedAt         *time.Time      `json:"shipped_at,omitempty"`
	TotalBase         *int64          `json:"total_base,omitempty"`
	DeliverTo         string          `json:"deliver_to,omitempty"`
	TokenID           string          `json:"token_id,omitempty"`
	SettleTx          string          `json:"settle_tx,omitempty"`
	MintTx            string          `json:"mint_tx,omitempty"`
}

// OrderBody maps an order to its body.
func OrderBody(o orders.Order) OrderJSON {
	if o.NFT != nil {
		return nftOrderBody(o)
	}
	items := make([]orderItemJSON, 0, len(o.Items))
	for _, it := range o.Items {
		items = append(items, orderItemJSON{ProductID: it.ProductID, Name: it.Name, Quantity: it.Quantity, UnitAmountMinor: &it.UnitAmount})
	}
	return OrderJSON{
		ID: o.ID, Kind: o.Kind, CheckoutSessionID: o.CheckoutSessionID, Status: o.Status, Currency: "usd",
		Items: items, TotalMinor: &o.TotalMinor, CreatedAt: o.CreatedAt, ShippedAt: o.ShippedAt,
	}
}

func nftOrderBody(o orders.Order) OrderJSON {
	items := make([]orderItemJSON, 0, len(o.NFT.Items))
	for _, it := range o.NFT.Items {
		items = append(items, orderItemJSON{ProductID: it.ProductID, Name: it.Name, Quantity: it.Quantity, UnitAmountBase: &it.UnitAmountBase})
	}
	body := OrderJSON{
		ID: o.ID, Kind: o.Kind, Status: o.Status, Items: items, CreatedAt: o.CreatedAt,
		TotalBase: &o.NFT.TotalBase, DeliverTo: o.NFT.DeliverTo, SettleTx: o.NFT.SettleTx, MintTx: o.NFT.MintTx,
	}
	if o.NFT.TokenID != nil {
		body.TokenID = strconv.FormatInt(*o.NFT.TokenID, 10)
	}
	return body
}

func (o *Orders) mount(r chi.Router) {
	r.Get("/v1/orders/{id}", o.get)
	r.With(limitBody).Post("/v1/orders/{id}/ship", o.ship)
	r.With(limitBody).Post("/v1/orders/{id}/refund", o.refund)
	if o.faults != nil {
		o.faults.mount(r)
	}
}

func (o *Orders) get(w http.ResponseWriter, r *http.Request) {
	order, err := o.orders.Get(r.Context(), o.db, chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, orders.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such order")
	case err != nil:
		shopRefusals.fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, OrderBody(order))
	}
}

// ship captures a paid order. Shipping twice captures once: the capture is keyed by the order ID.
func (o *Orders) ship(w http.ResponseWriter, r *http.Request) { o.orderStep(w, r, o.orders.Ship) }

// refund reverses or refunds an order, whichever its state calls for, once: the call is keyed by the order ID.
func (o *Orders) refund(w http.ResponseWriter, r *http.Request) { o.orderStep(w, r, o.orders.Refund) }

// orderStep runs an admin step on one order. It needs the admin key, then an Idempotency-Key like every POST.
func (o *Orders) orderStep(w http.ResponseWriter, r *http.Request, step func(context.Context, pgx.Tx, string) (orders.Order, error)) {
	if !o.admin.require(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	if !orders.ValidOrderID(id) {
		writeError(w, http.StatusNotFound, "not_found", "no such order")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !validKey(w, key, shopRefusals) {
		return
	}
	body, ok := readBody(w, r, shopRefusals)
	if !ok {
		return
	}
	release, err := o.orders.Admit(r.Context())
	if err != nil {
		shopRefusals.fail(w, r, err)
		return
	}
	defer release()
	sum := sha256.Sum256(body)
	runOnce(w, r, o.keys, adminCaller, key, sum[:], func(tx pgx.Tx) (idempotency.Reply, error) {
		order, err := step(r.Context(), tx, id)
		switch {
		case errors.Is(err, orders.ErrNotFound):
			return jsonReply(http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such order"})
		case errors.Is(err, orders.ErrWrongState):
			return jsonReply(http.StatusConflict, map[string]string{"error": "wrong_state", "message": "the order is not in a state that allows this"})
		case errors.Is(err, orders.ErrAcquirerUnavailable):
			return jsonReply(http.StatusServiceUnavailable, map[string]string{
				"error": "acquirer_unavailable", "message": "the card acquirer did not answer; repeat the request with the same Idempotency-Key",
			})
		case err != nil:
			return idempotency.Reply{}, err
		}
		return jsonReply(http.StatusOK, OrderBody(order))
	}, shopRefusals)
}
