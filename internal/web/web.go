// Package web serves the shop's read-only pages: the front page with the most recent orders refreshed by htmx, the
// shop grid, a product and an order (ADR 0029, ADR 0036). The pages have no forms, no login and show no token, key,
// payer or delivery data (P4).
package web

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/a-h/templ"
	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
)

// recentOrders is how many orders the front page lists.
const recentOrders = 20

//go:embed static
var static embed.FS

// Catalog is what the pages read products from.
type Catalog interface {
	Search(ctx context.Context, f catalog.Filter) ([]catalog.Product, error)
}

// Deps are what the pages need. API serves /v1 and every other route the pages do not own.
type Deps struct {
	API     http.Handler
	Catalog Catalog
	DB      db.DBTX
}

// New returns the pages in front of d.API: `GET /`, `/shop`, `/products/{id}`, `/orders/{id}` and `/static/...` are
// the pages', and every other request goes to d.API unchanged. A plain switch, not a ServeMux, so the API never sees
// a path cleaned or redirected (ADR 0033).
func New(d Deps) http.Handler {
	// Go's own type table has no .woff2, and the pages send nosniff, so a font served without its type would not load.
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	assets, _ := fs.Sub(static, "static")
	files := secure(http.StripPrefix("/static/", http.FileServerFS(assets)))
	home, shop := secure(http.HandlerFunc(d.home)), secure(http.HandlerFunc(d.shop))
	product, order := secure(http.HandlerFunc(d.product)), secure(http.HandlerFunc(d.order))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case read && r.URL.Path == "/":
			home.ServeHTTP(w, r)
		case read && r.URL.Path == "/shop":
			shop.ServeHTTP(w, r)
		case read && strings.HasPrefix(r.URL.Path, "/products/"):
			product.ServeHTTP(w, r)
		case read && strings.HasPrefix(r.URL.Path, "/orders/"):
			order.ServeHTTP(w, r)
		case read && strings.HasPrefix(r.URL.Path, "/static/"):
			files.ServeHTTP(w, r)
		default:
			d.API.ServeHTTP(w, r)
		}
	})
}

// secure sets the headers every page response gets: nothing is cached, and only the shop's own script, styles and
// fonts load.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (d Deps) home(w http.ResponseWriter, r *http.Request) {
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
	render(w, r, homeView(newHomePage(products, recent)))
}

func (d Deps) shop(w http.ResponseWriter, r *http.Request) {
	q, err := parseShopQuery(r.URL.Query())
	if err != nil {
		http.Error(w, "That shop address is not valid. Open the shop from its menu.", http.StatusBadRequest)
		return
	}
	kind := catalog.KindGoods
	if q.Kind == kindNFTs {
		kind = catalog.KindNFT
	}
	products, err := d.Catalog.Search(r.Context(), catalog.Filter{Kind: kind})
	if err != nil {
		d.fail(w, r, err)
		return
	}
	render(w, r, shopView(newShopPage(q, products)))
}

func (d Deps) product(w http.ResponseWriter, r *http.Request) {
	// shortcut: reads the whole catalog to find one product and its sizes; fine for tens of products, add a Get and a
	// sizes query to Catalog once the catalog reaches the hundreds.
	products, err := d.Catalog.Search(r.Context(), catalog.Filter{})
	if err != nil {
		d.fail(w, r, err)
		return
	}
	p, ok := newProductPage(strings.TrimPrefix(r.URL.Path, "/products/"), products)
	if !ok {
		http.Error(w, "No such product. Pick one from the shop.", http.StatusNotFound)
		return
	}
	render(w, r, productView(p))
}

func (d Deps) order(w http.ResponseWriter, r *http.Request) {
	row, err := db.New(d.DB).GetOrderForPage(r.Context(), strings.TrimPrefix(r.URL.Path, "/orders/"))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "No such order. Check the order ID on the front page.", http.StatusNotFound)
		return
	}
	if err != nil {
		d.fail(w, r, err)
		return
	}
	p, err := newOrderPage(row)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	render(w, r, orderView(p))
}

func render(w http.ResponseWriter, r *http.Request, c templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = c.Render(r.Context(), w) // a failed write means the browser left
}

func (Deps) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "page read failed", "error", err)
	http.Error(w, "Something went wrong. Try again in a moment.", http.StatusInternalServerError)
}
