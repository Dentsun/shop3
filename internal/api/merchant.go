package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// MerchantInfo is what the shop publishes about itself.
type MerchantInfo struct {
	Name            string
	MerchantID      string
	MCC             string
	PaymentProvider string
	PublicURL       string // no trailing slash
}

// Merchant serves GET /v1/merchant, the descriptor a payer reads before it pays. It has no x402 block yet: the
// chain settings arrive with the NFT purchase route (ADR 0015).
type Merchant struct{ body merchantJSON }

type merchantJSON struct {
	Name            string       `json:"name"`
	MerchantID      string       `json:"merchant_id"`
	Category        string       `json:"category"`
	PaymentProvider string       `json:"payment_provider"`
	Checkout        checkoutJSON `json:"checkout"`
	MCPURL          string       `json:"mcp_url"`
}

type checkoutJSON struct {
	BaseURL    string `json:"base_url"`
	APIVersion string `json:"api_version"`
}

// NewMerchant returns the descriptor handler.
func NewMerchant(info MerchantInfo) *Merchant {
	return &Merchant{body: merchantJSON{
		Name: info.Name, MerchantID: info.MerchantID, Category: info.MCC, PaymentProvider: info.PaymentProvider,
		Checkout: checkoutJSON{BaseURL: info.PublicURL, APIVersion: acpVersion}, MCPURL: info.PublicURL + "/mcp",
	}}
}

func (m *Merchant) mount(r chi.Router) {
	r.Get("/v1/merchant", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, m.body) })
}
