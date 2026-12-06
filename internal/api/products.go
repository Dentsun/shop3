package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/Dentsun/shop3/internal/catalog"
)

// Catalog is the product store the handlers read; *catalog.Store satisfies it.
type Catalog interface {
	Search(ctx context.Context, f catalog.Filter) ([]catalog.Product, error)
	Get(ctx context.Context, id string) (catalog.Product, error)
}

// ProductJSON is the product body REST and MCP both return.
type ProductJSON struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	PriceMinor  *int64 `json:"price_minor,omitempty"`
	PriceBase   *int64 `json:"price_base,omitempty"`
	Currency    string `json:"currency"`
	Image       string `json:"image,omitempty"`
}

// ProductBody maps a product to its body.
func ProductBody(p catalog.Product) ProductJSON {
	return ProductJSON{
		ID: p.ID, Kind: p.Kind, Name: p.Name, Description: p.Description, Category: p.Category,
		PriceMinor: p.PriceMinor, PriceBase: p.PriceBase, Currency: p.Currency(), Image: p.Image,
	}
}

func mountProducts(r chi.Router, products Catalog) {
	r.Get("/v1/products", func(w http.ResponseWriter, req *http.Request) {
		filter, err := filterFromQuery(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		found, err := products.Search(req.Context(), filter)
		if err != nil {
			writeCatalogError(w, req, err)
			return
		}
		out := make([]ProductJSON, 0, len(found))
		for _, p := range found {
			out = append(out, ProductBody(p))
		}
		writeJSON(w, http.StatusOK, map[string][]ProductJSON{"products": out})
	})
	r.Get("/v1/products/{id}", func(w http.ResponseWriter, req *http.Request) {
		p, err := products.Get(req.Context(), chi.URLParam(req, "id"))
		if err != nil {
			writeCatalogError(w, req, err)
			return
		}
		writeJSON(w, http.StatusOK, ProductBody(p))
	})
}

// filterFromQuery treats an empty parameter as absent and ignores unknown ones.
func filterFromQuery(req *http.Request) (catalog.Filter, error) {
	q := req.URL.Query()
	f := catalog.Filter{Query: q.Get("q"), Kind: q.Get("kind")}
	var err error
	if f.MaxPriceMinor, err = priceParam(q.Get("max_price_minor"), "max_price_minor"); err != nil {
		return f, err
	}
	f.MaxPriceBase, err = priceParam(q.Get("max_price_base"), "max_price_base")
	return f, err
}

func priceParam(raw, name string) (*int64, error) {
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be a whole number", name)
	}
	return &v, nil
}

func writeCatalogError(w http.ResponseWriter, req *http.Request, err error) {
	switch {
	case errors.Is(err, catalog.ErrInvalidFilter):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such product")
	default:
		slog.ErrorContext(req.Context(), "catalog request failed", "path", req.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "the shop could not answer; try again")
	}
}

func writeError(w http.ResponseWriter, code int, kind, message string) {
	writeJSON(w, code, map[string]string{"error": kind, "message": message})
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
