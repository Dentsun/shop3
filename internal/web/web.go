// Package web serves the shop's read-only page: the catalog and the most recent orders, refreshed by htmx
// (ADR 0029). The page has no forms, no login and shows no token, key or payer data (P4).
package web

import (
	"context"
	"embed"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
)

// recentOrders is how many orders the page lists.
const recentOrders = 20

//go:embed static
var static embed.FS

// Catalog is what the page reads products from.
type Catalog interface {
	Search(ctx context.Context, f catalog.Filter) ([]catalog.Product, error)
}

// Deps are what the page needs. API serves /v1 and every other route the page does not own.
type Deps struct {
	API     http.Handler
	Catalog Catalog
	DB      db.DBTX
}

// New returns the page in front of d.API: `GET /` and `GET /static/...` are the page's, and every other request goes
// to d.API unchanged. A plain switch, not a ServeMux, so the API never sees a path cleaned or redirected (ADR 0033).
func New(d Deps) http.Handler {
	assets, _ := fs.Sub(static, "static")
	files := secure(http.StripPrefix("/static/", http.FileServerFS(assets)))
	index := secure(http.HandlerFunc(d.index))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case read && r.URL.Path == "/":
			index.ServeHTTP(w, r)
		case read && strings.HasPrefix(r.URL.Path, "/static/"):
			files.ServeHTTP(w, r)
		default:
			d.API.ServeHTTP(w, r)
		}
	})
}

// secure sets the headers every page response gets: nothing is cached, and only the shop's own script runs.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (d Deps) index(w http.ResponseWriter, r *http.Request) {
	products, err := d.Catalog.Search(r.Context(), catalog.Filter{})
	if err != nil {
		d.fail(w, r, err)
		return
	}
	recent, err := db.New(d.DB).ListRecentOrders(r.Context(), recentOrders)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	p := page{Products: productRows(products), Orders: make([]orderRow, len(recent))}
	for i, o := range recent {
		p.Orders[i] = orderRow{ID: o.ID, Kind: o.Kind, Status: o.Status, Total: total(o.TotalMinor, o.TotalBase), Created: o.CreatedAt.UTC().Format("2006-01-02 15:04:05")}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = index(p).Render(r.Context(), w) // a failed write means the browser left
}

func (Deps) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "page read failed", "error", err)
	http.Error(w, "Something went wrong. Try again in a moment.", http.StatusInternalServerError)
}
