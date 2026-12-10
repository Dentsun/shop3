package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-chi/chi/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/x402"
)

// Sales runs NFT sales; *nftsale.Service satisfies it.
type Sales interface {
	Purchase(ctx context.Context, in nftsale.Input) (nftsale.Result, error)
	Repeat(ctx context.Context, in nftsale.Input) (nftsale.Result, error)
	Metadata(ctx context.Context, tokenID string) (nftsale.Metadata, error)
	// SoldOut reports whether today's sales in total are at the cap.
	SoldOut(ctx context.Context) (bool, error)
}

// NFTs serves the x402-protected purchase route and the token metadata. The purchase route takes no
// Idempotency-Key: the signed payment's (payer, nonce) is its key.
type NFTs struct {
	products  Catalog
	verifier  x402.Verifier
	sales     Sales
	publicURL string // no trailing slash
	faults    *faults.Switches
}

// NewNFTs returns the purchase handler.
func NewNFTs(products Catalog, verifier x402.Verifier, sales Sales, publicURL string) *NFTs {
	return &NFTs{products: products, verifier: verifier, sales: sales, publicURL: publicURL}
}

// WithFaults gives the handler the test hazard switches; wrong_payee acts in the 402 offer.
func (n *NFTs) WithFaults(sw *faults.Switches) *NFTs {
	n.faults = sw
	return n
}

func (n *NFTs) mount(r chi.Router) {
	r.With(limitBody).Post("/v1/nfts/{id}/purchase", n.purchase)
	r.Get("/v1/nfts/metadata/{tokenId}", n.metadata)
}

const missingPayment = "PAYMENT-SIGNATURE header is required"

// purchase answers 402 with the terms when no payment comes, and verifies one when it does. A payment that passes
// is recorded with its order, settled, and minted (ADR 0024): 200 with the receipt, or 202 when the sale outlasts
// the request's budget. A repeat of the same payment answers with the stored sale.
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
		if n.offerSoldOut(w, r) {
			return
		}
		n.requirePayment(w, resource, product, "payment_required", missingPayment, "payment_required")
		return
	}

	verified, err := n.verifier.Verify(header, price)
	if err != nil {
		var refusal *x402.Refusal
		switch {
		case !errors.As(err, &refusal):
			n.fail(w, r, err)
		case refusal.Malformed:
			writeError(w, http.StatusBadRequest, refusal.Code, refusal.Message())
		case (refusal.Code == x402.CodeValidAfter || refusal.Code == x402.CodeValidBefore) && n.answerRepeat(w, r, header, product, deliverTo):
		default:
			n.requirePayment(w, resource, product, refusal.Code, refusal.Message(), refusal.Code)
		}
		return
	}
	res, err := n.sales.Purchase(r.Context(), n.input(verified, product, deliverTo))
	n.answer(w, r, resource, product, res, err)
}

func (n *NFTs) input(v x402.Verified, p catalog.Product, deliverTo string) nftsale.Input {
	if deliverTo == "" {
		deliverTo = v.Payer
	}
	return nftsale.Input{Payment: v, ProductID: p.ID, Name: p.Name, Image: p.Image, Price: *p.PriceBase, DeliverTo: deliverTo}
}

// answerRepeat serves a payment whose window has closed, which only a payment the shop accepted earlier can still
// get an answer for. The signature must check out first, so the payer's address alone never buys a receipt. It
// reports whether it answered; false leaves the original refusal to the caller.
func (n *NFTs) answerRepeat(w http.ResponseWriter, r *http.Request, header string, p catalog.Product, deliverTo string) bool {
	v, err := n.verifier.VerifyIgnoringWindow(header, *p.PriceBase)
	if err != nil {
		return false
	}
	res, err := n.sales.Repeat(r.Context(), n.input(v, p, deliverTo))
	if errors.Is(err, nftsale.ErrNotFound) {
		return false
	}
	n.answer(w, r, n.publicURL+"/v1/nfts/"+p.ID+"/purchase", p, res, err)
	return true
}

// answer writes a sale as the reply. A delivered sale is 200 with the receipt. One still in progress, or settled but
// mint_failed, is 202 and carries PAYMENT-RESPONSE only once the payment has settled. A failed one is 402 with the
// reason, in the offer's error field, the body and a PAYMENT-RESPONSE with success false.
func (n *NFTs) answer(w http.ResponseWriter, r *http.Request, resource string, p catalog.Product, res nftsale.Result, err error) {
	switch {
	case errors.Is(err, nftsale.ErrPaymentUsed):
		writeError(w, http.StatusConflict, x402.CodePaymentUsed, "this signed payment was already used for another purchase")
		return
	case errors.Is(err, nftsale.ErrSoldOut):
		n.writeSoldOut(w)
		return
	case err != nil:
		n.fail(w, r, err)
		return
	}
	payer := common.HexToAddress(res.Payer).Hex()
	switch res.State {
	case nftsale.Delivered:
		if !n.setSettlement(w, r, x402.Settlement{Success: true, Transaction: res.SettleTx, Network: n.verifier.Terms.Network(), Payer: payer}) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"order_id": res.OrderID, "payment_id": res.PaymentID, "status": res.Status, "product_id": res.ProductID,
			"token_id": res.TokenID, "settle_tx": res.SettleTx, "mint_tx": res.MintTx, "deliver_to": res.DeliverTo,
			"permalink_url": res.PermalinkURL,
		})
	case nftsale.Failed:
		if !n.setSettlement(w, r, x402.Settlement{ErrorReason: res.Reason, Network: n.verifier.Terms.Network(), Payer: payer}) {
			return
		}
		n.requirePayment(w, resource, p, res.Reason, x402.Refuse(res.Reason).Message(), res.Reason)
	default:
		if res.SettleTx != "" && !n.setSettlement(w, r, x402.Settlement{Success: true, Transaction: res.SettleTx, Network: n.verifier.Terms.Network(), Payer: payer}) {
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{
			"order_id": res.OrderID, "payment_id": res.PaymentID, "status": res.Status, "permalink_url": res.PermalinkURL,
		})
	}
}

// offerSoldOut answers 409 in place of the offer when today's sales are at the cap, and reports whether it did. The
// count takes no lock, so it only spares a buyer a signature; the sale itself has the final say. A failed count
// serves the offer.
func (n *NFTs) offerSoldOut(w http.ResponseWriter, r *http.Request) bool {
	sold, err := n.sales.SoldOut(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "nft sold-out check failed; serving the offer", "error", err)
		return false
	}
	if sold {
		n.writeSoldOut(w)
	}
	return sold
}

// writeSoldOut is the mint limits' 409, with Retry-After set to the seconds until the limits reset at UTC midnight.
func (n *NFTs) writeSoldOut(w http.ResponseWriter) {
	now := n.verifier.Clock.Now()
	wait := nftsale.DayStart(now).Add(24 * time.Hour).Sub(now)
	w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10))
	writeError(w, http.StatusConflict, "sold_out_today", "sold out for today")
}

func (n *NFTs) setSettlement(w http.ResponseWriter, r *http.Request, s x402.Settlement) bool {
	header, err := x402.EncodeSettlement(s)
	if err != nil {
		n.fail(w, r, err)
		return false
	}
	w.Header().Set(x402.HeaderResponse, header)
	return true
}

// metadata serves the ERC-721 metadata of a token; the token's product comes from the chain.
func (n *NFTs) metadata(w http.ResponseWriter, r *http.Request) {
	m, err := n.sales.Metadata(r.Context(), chi.URLParam(r, "tokenId"))
	switch {
	case errors.Is(err, nftsale.ErrNoSuchToken):
		writeError(w, http.StatusNotFound, "not_found", "no such token")
	case err != nil:
		n.fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, m)
	}
}

// requirePayment answers 402: the offer in the header, with the failed check named in its error field, and a
// shop-style error body.
func (n *NFTs) requirePayment(w http.ResponseWriter, resource string, p catalog.Product, code, message, headerError string) {
	offered := n.verifier.Terms // a copy: the verifier keeps refusing a payment to anyone but the real wallet
	if n.faults.WrongPayee() {
		offered.PayTo = faults.WrongPayeeAddress
	}
	header, err := x402.EncodeRequired(offered.Required(resource, p.Name, *p.PriceBase, headerError))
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
