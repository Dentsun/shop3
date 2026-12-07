package api

import (
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/orders"
)

// acpVersion is the Agentic Commerce Protocol release the checkout routes follow.
const acpVersion = "2026-04-17"

// Payment handler values, as ACP's published example publishes them. The shop serves none of these URLs.
const (
	handlerID        = orders.CardHandlerID
	handlerName      = "dev.acp.tokenized.card"
	handlerVersion   = "2026-01-22"
	handlerSpec      = "https://acp.dev/handlers/tokenized.card"
	handlerConfigURL = "https://acp.dev/schemas/handlers/tokenized.card/config.json"
	handlerCardURL   = "https://acp.dev/schemas/handlers/tokenized.card/instrument.json"
)

// SessionBody maps a session to the ACP body, the one REST and MCP both return. Slices are never nil, so empty lists serialize as [] and not null.
func SessionBody(s checkout.Session) CheckoutSession {
	lines := make([]LineItem, 0, len(s.Items))
	for _, it := range s.Items {
		lineTotal := it.UnitAmount * int64(it.Quantity)
		lines = append(lines, LineItem{
			Id: it.ID, Quantity: it.Quantity, Name: it.Name, UnitAmount: it.UnitAmount,
			Item:   Item{Id: it.ProductID, Name: it.Name, UnitAmount: it.UnitAmount},
			Totals: totals(lineTotal),
		})
	}
	msgs := make([]MessageError, 0, len(s.Messages))
	for _, m := range s.Messages {
		wire := MessageError{Type: MessageErrorTypeError, Code: MessageErrorCode(m.Code), ContentType: Plain, Content: m.Content}
		if m.Param != "" {
			wire.Param = &m.Param
		}
		msgs = append(msgs, wire)
	}
	return CheckoutSession{
		Id: s.ID, Protocol: ProtocolVersion{Version: acpVersion}, Status: CheckoutSessionStatus(s.Status),
		Currency: s.Currency, LineItems: lines, Totals: totals(s.TotalMinor), Messages: msgs,
		FulfillmentOptions: []map[string]any{}, Links: []map[string]any{},
		Capabilities: Capabilities{Payment: struct {
			Handlers []PaymentHandler `json:"handlers"`
		}{Handlers: []PaymentHandler{{
			Id: handlerID, Name: handlerName, Version: handlerVersion, Spec: handlerSpec,
			RequiresDelegatePayment: true, RequiresPciCompliance: false, Psp: s.PaymentProvider,
			ConfigSchema: handlerConfigURL, InstrumentSchemas: []string{handlerCardURL},
			Config: struct {
				MerchantId string `json:"merchant_id"`
				Psp        string `json:"psp"`
			}{MerchantId: s.MerchantID, Psp: s.PaymentProvider},
		}}}},
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, ExpiresAt: s.ExpiresAt,
	}
}

func totals(amount int64) []Total {
	return []Total{
		{Type: TotalTypeSubtotal, DisplayText: "Subtotal", Amount: amount},
		{Type: TotalTypeTotal, DisplayText: "Total", Amount: amount},
	}
}
