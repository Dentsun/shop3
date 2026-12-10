// Package web serves the shop's pages: the front page with the most recent orders refreshed by htmx, the shop grid,
// a product, an order (ADR 0029, ADR 0036), and the bag a person pays from by card (ADR 0037, ADR 0038). There is no
// login, and the pages show no token, key, payer or delivery data (P4). The card goes from the browser to the
// acquirer; the shop sees only the token.
package web

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/ratelimit"
)

// pagePolicy is every page's Content-Security-Policy: only the shop's own script, styles, fonts and pictures load,
// and forms post only to the shop. The Bag page adds the acquirer to connect-src in network-sim mode (bagPolicy).
const pagePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// recentOrders is how many orders the front page lists.
const recentOrders = 20

//go:embed static
var static embed.FS

// Catalog is what the pages read products from.
type Catalog interface {
	Search(ctx context.Context, f catalog.Filter) ([]catalog.Product, error)
}

// Deps are what the pages need. API serves /v1 and every other route the pages do not own. The bag's fields are
// needed only once a request carries a valid page-session cookie or posts to the bag.
type Deps struct {
	API     http.Handler
	Catalog Catalog
	DB      db.DBTX
	// Sessions is the checkout service: a bag is a page session's open checkout session.
	Sessions *checkout.Service
	// Payments runs the payment step the complete API route also runs.
	Payments *orders.Service
	// Keys runs each page POST once per key, in its own transaction.
	Keys  *idempotency.Store
	Clock clock.Clock
	// PageKey signs the page-session cookie. Empty, no cookie is trusted.
	PageKey []byte
	// SecureCookie marks the cookie Secure: the shop's public URL is https.
	SecureCookie bool
	// AcquirerBase is where the card script tokenizes: "/mock-acquirer" on the shop's own origin, or network-sim's
	// browser URL.
	AcquirerBase string
	// SessionLimit and AddressLimit throttle GET /bag/quote and POST /bag, /bag/remove, /bag/address and /bag/pay per page session
	// and per client address (ADR 0040). Nil leaves that limit off. TrustProxy says where the address comes from.
	SessionLimit, AddressLimit *ratelimit.Limiter
	TrustProxy                 bool
}

// New returns the pages in front of d.API: `GET /`, `/shop`, `/products/{id}`, `/orders/{id}`, `/bag`, `/bag/quote`
// and `/static/...`, and `POST /bag`, `/bag/remove`, `/bag/address` and `/bag/pay` are the pages', and every other request goes to
// d.API unchanged. A plain switch, not a ServeMux, so the API never sees a path cleaned or redirected (ADR 0033).
func New(d Deps) http.Handler {
	// Go's own type table has no .woff2, and the pages send nosniff, so a font served without its type would not load.
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	assets, _ := fs.Sub(static, "static")
	files := secure(http.StripPrefix("/static/", http.FileServerFS(assets)))
	home, shop := secure(http.HandlerFunc(d.home)), secure(http.HandlerFunc(d.shop))
	product, order := secure(http.HandlerFunc(d.product)), secure(http.HandlerFunc(d.order))
	bag, quote := secure(http.HandlerFunc(d.bag)), secure(d.limit(http.HandlerFunc(d.bagQuote)))
	// CSRF is the standard library's cross-origin check plus the cookie's SameSite=Strict (ADR 0037); a refused
	// request gets its 403 here and never reaches a handler. The limit sits outside it, so a request over the limit
	// is refused before anything reads a form or the database.
	posts := secure(d.limit(http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bag":
			d.bagAdd(w, r)
		case "/bag/remove":
			d.bagRemove(w, r)
		case "/bag/address":
			d.bagAddress(w, r)
		default:
			d.bagPay(w, r)
		}
	}))))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case read && r.URL.Path == "/bag":
			bag.ServeHTTP(w, r)
		case read && r.URL.Path == "/bag/quote":
			quote.ServeHTTP(w, r)
		case r.Method == http.MethodPost && (r.URL.Path == "/bag" || r.URL.Path == "/bag/remove" || r.URL.Path == "/bag/address" || r.URL.Path == "/bag/pay"):
			posts.ServeHTTP(w, r)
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

// limit answers 429 with Retry-After once the client address or the request's page session has used its bucket. A
// request with no valid cookie counts against its address only. The page session is the verified cookie's, so a
// forged cookie buys no bucket of its own.
func (d Deps) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wait, ok := time.Duration(0), true
		if d.AddressLimit != nil {
			wait, ok = d.AddressLimit.Allow(ratelimit.ClientAddr(r, d.TrustProxy))
		}
		if id, has := d.pageID(r); ok && has && d.SessionLimit != nil {
			wait, ok = d.SessionLimit.Allow(id)
		}
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			http.Error(w, "Too many requests. Wait a moment and try again.", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// secure sets the headers every page response gets: nothing is cached, and pagePolicy.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", pagePolicy)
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
	h := newHomePage(products, recent)
	if h.Bag, err = d.bagCount(r); err != nil {
		d.fail(w, r, err)
		return
	}
	render(w, r, homeView(h))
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
	s := newShopPage(q, products)
	if s.Bag, err = d.bagCount(r); err != nil {
		d.fail(w, r, err)
		return
	}
	render(w, r, shopView(s))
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
	p.AddKey = formKey()
	if p.Bag, err = d.bagCount(r); err != nil {
		d.fail(w, r, err)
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
	if p.Bag, err = d.bagCount(r); err != nil {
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
