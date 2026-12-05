package api

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
)

// MerchantInfo is what the shop publishes about itself.
type MerchantInfo struct {
	Name            string
	MerchantID      string
	MCC             string
	PaymentProvider string
	PublicURL       string    // no trailing slash
	X402            *X402Info // nil leaves the x402 block out
}

// Merchant serves GET /v1/merchant, the descriptor a payer reads before it pays. It has an x402 block only when the
// NFT purchase route is on (ADR 0015, ADR 0017).
type Merchant struct{ body merchantJSON }

type merchantJSON struct {
	Name            string       `json:"name"`
	MerchantID      string       `json:"merchant_id"`
	Category        string       `json:"category"`
	PaymentProvider string       `json:"payment_provider"`
	Checkout        checkoutJSON `json:"checkout"`
	X402            *X402Info    `json:"x402,omitempty"`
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
		Checkout: checkoutJSON{BaseURL: info.PublicURL, APIVersion: acpVersion}, X402: info.X402, MCPURL: info.PublicURL + "/mcp",
	}}
}

func (m *Merchant) mount(r chi.Router) {
	r.Get("/v1/merchant", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, m.body) })
}

// X402Info is the descriptor's x402 block: where a payer's NFT payment goes. Every NFT purchase accepts deliver_to.
type X402Info struct {
	Network string
	Asset   string
	PayTo   string
}

// MarshalJSON adds the fixed deliver_to flag.
func (x X402Info) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Network   string `json:"network"`
		Asset     string `json:"asset"`
		PayTo     string `json:"pay_to"`
		DeliverTo bool   `json:"deliver_to"`
	}{x.Network, x.Asset, x.PayTo, true})
}
