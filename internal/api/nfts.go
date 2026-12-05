package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-chi/chi/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/x402"
)

// PaymentRecorder accepts a verified payment; *x402.Store satisfies it.
type PaymentRecorder interface {
	Record(ctx context.Context, v x402.Verified, productID, deliverTo string) (string, error)
}

// NFTs serves the x402-protected purchase route. It takes no Idempotency-Key: the signed payment's (payer, nonce)
// is its key.
type NFTs struct {
	products  Catalog
	verifier  x402.Verifier
	payments  PaymentRecorder
	publicURL string // no trailing slash
}

// NewNFTs returns the purchase handler.
func NewNFTs(products Catalog, verifier x402.Verifier, payments PaymentRecorder, publicURL string) *NFTs {
	return &NFTs{products: products, verifier: verifier, payments: payments, publicURL: publicURL}
}

func (n *NFTs) mount(r chi.Router) {
	r.With(limitBody).Post("/v1/nfts/{id}/purchase", n.purchase)
}

const missingPayment = "PAYMENT-SIGNATURE header is required"

// purchase answers 402 with the terms when no payment comes, and verifies one when it does. A payment that passes
// is recorded as pending; settling and minting follow in the next step (ADR 0017), so the reply is 202 and carries
// no PAYMENT-RESPONSE.
func (n *NFTs) purchase(w http.ResponseWriter, r *http.Request) {
	product, err := n.products.Get(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, catalog.ErrNotFound) || (err == nil && (product.Kind != catalog.KindNFT || product.PriceBase == nil)) {
		writeError(w, http.StatusNotFound, "not_found", "no such NFT")
		return
	}
	if err != nil {
		n.fail(w, r, err)
		return
	}
	deliverTo, ok := readDeliverTo(w, r)
	if !ok {
		return
	}
	price := *product.PriceBase
	resource := n.publicURL + "/v1/nfts/" + product.ID + "/purchase"
	header := r.Header.Get(x402.HeaderSignature)
	if header == "" {
		n.requirePayment(w, resource, product, "payment_required", missingPayment, "payment_required")
		return
	}

	verified, err := n.verifier.Verify(header, price)
	if err != nil {
		var refusal *x402.Refusal
		if !errors.As(err, &refusal) {
			n.fail(w, r, err)
		} else if refusal.Malformed {
			writeError(w, http.StatusBadRequest, refusal.Code, refusal.Message())
		} else {
			n.requirePayment(w, resource, product, refusal.Code, refusal.Message(), refusal.Code)
		}
		return
	}
	if deliverTo == "" {
		deliverTo = verified.Payer
	}
	id, err := n.payments.Record(r.Context(), verified, product.ID, deliverTo)
	var refusal *x402.Refusal
	switch {
	case errors.As(err, &refusal):
		n.requirePayment(w, resource, product, refusal.Code, refusal.Message(), refusal.Code)
	case err != nil:
		n.fail(w, r, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"payment_id": id, "status": "pending"})
	}
}

// requirePayment answers 402: the offer in the header, with the failed check named in its error field, and a
// shop-style error body.
func (n *NFTs) requirePayment(w http.ResponseWriter, resource string, p catalog.Product, code, message, headerError string) {
	header, err := x402.EncodeRequired(n.verifier.Terms.Required(resource, p.Name, *p.PriceBase, headerError))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "the shop could not answer; try again")
		return
	}
	w.Header().Set(x402.HeaderRequired, header)
	writeError(w, http.StatusPaymentRequired, code, message)
}

// fail logs the cause and never the request: the payment header carries a signature (P4).
func (n *NFTs) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "nft purchase failed", "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "the shop could not answer; try again")
}

// readDeliverTo reads the optional body {"deliver_to": "0x..."}. It returns "" when the NFT goes to the payer, and
// the address in lower case otherwise, the form payments are stored in.
func readDeliverTo(w http.ResponseWriter, r *http.Request) (string, bool) {
	body, ok := readBody(w, r, shopRefusals)
	if !ok {
		return "", false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return "", true
	}
	var in struct {
		DeliverTo string `json:"deliver_to"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.More() {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body must be JSON like {\"deliver_to\": \"0x...\"}")
		return "", false
	}
	if in.DeliverTo == "" {
		return "", true
	}
	if !strings.HasPrefix(in.DeliverTo, "0x") || !common.IsHexAddress(in.DeliverTo) || common.HexToAddress(in.DeliverTo) == (common.Address{}) {
		writeError(w, http.StatusBadRequest, "invalid_request", "deliver_to must be a 0x address, and not the zero address")
		return "", false
	}
	return strings.ToLower(in.DeliverTo), true
}
