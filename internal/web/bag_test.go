package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/checkout"
)

const testPageKey = "web-test-page-key-not-a-secret-0000" //nolint:gosec // throwaway test value

// pageHandler is newHandler with a page key and the given acquirer base. Sessions, Payments and Keys stay nil, so a
// handler that reached the database would panic.
func pageHandler(acquirerBase string) http.Handler {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") })
	return New(Deps{API: api, Catalog: fixture(), PageKey: []byte(testPageKey), AcquirerBase: acquirerBase})
}

func postForm(h http.Handler, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestPageSession_CookieAttributes(t *testing.T) {
	const id = "ps_0123456789abcdef0123456789abcdef"
	for _, secure := range []bool{false, true} {
		d := Deps{PageKey: []byte(testPageKey), SecureCookie: secure}
		c := d.pageCookie(id)
		if c.Name != "shop3_page" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure != secure {
			t.Fatalf("secure=%v: cookie %+v", secure, c)
		}
		gotID, mac, ok := strings.Cut(c.Value, ".")
		if !ok || gotID != id || len(mac) != 64 {
			t.Fatalf("value %q is not <id>.<mac>", c.Value)
		}
		r := httptest.NewRequest(http.MethodGet, "/bag", nil)
		r.AddCookie(c)
		if got, ok := d.pageID(r); !ok || got != id {
			t.Fatalf("own cookie does not verify: %q %v", got, ok)
		}
	}
	// An empty key verifies nothing, so a handler without one never trusts a cookie.
	r := httptest.NewRequest(http.MethodGet, "/bag", nil)
	r.AddCookie(Deps{}.pageCookie(id))
	if _, ok := (Deps{}).pageID(r); ok {
		t.Fatal("a cookie verified with no page key")
	}
}

func TestBagPost_CrossSiteRefused(t *testing.T) {
	h := pageHandler("")
	form := url.Values{"product_id": {"tee-black-m"}, "key": {"k1"}}
	for _, path := range []string{"/bag", "/bag/remove", "/bag/pay"} {
		for name, headers := range map[string]map[string]string{
			"Sec-Fetch-Site cross-site": {"Sec-Fetch-Site": "cross-site"},
			"another Origin":            {"Origin": "https://evil.test"},
		} {
			if rec := postForm(h, path, form, headers); rec.Code != http.StatusForbidden {
				t.Errorf("%s with %s: %d, want 403", path, name, rec.Code)
			}
		}
	}
}

func TestBagPay_RejectsCardFields(t *testing.T) {
	h := pageHandler("")
	same := map[string]string{"Sec-Fetch-Site": "same-origin"}
	const pan = "4000000000000002"
	for _, field := range []string{"number", "expiry", "pan", "card", "anything"} {
		for name, form := range map[string]url.Values{
			"alone":                {field: {pan}},
			"beside token and key": {field: {pan}, "token": {"tok_1"}, "key": {"k1"}},
		} {
			rec := postForm(h, "/bag/pay", form, same)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s: %d, want 400", field, name, rec.Code)
			}
			if strings.Contains(rec.Body.String(), pan) {
				t.Errorf("%s %s: the 400 echoes the value", field, name)
			}
		}
	}
}

// bagFixture is a ready bag of two lines.
func bagFixture() bagPage {
	return newBagPage(checkout.Session{
		ID: "cs_0123456789abcdef0123456789abcdef", Status: checkout.ReadyForPayment, Currency: "usd", MerchantID: "SHOP30000000001",
		Items: []checkout.Item{
			{ID: "li_1", ProductID: "tee-black-m", Name: "Black Tee (M)", Image: "/static/products/tee-black.png", UnitAmount: 3500, Quantity: 2},
			{ID: "li_2", ProductID: "cap-black", Name: "Black Cap", UnitAmount: 1800, Quantity: 1},
		},
		TotalMinor: 8800,
	}, "/mock-acquirer")
}

var (
	formPattern  = regexp.MustCompile(`(?s)<form.*?</form>`)
	namePattern  = regexp.MustCompile(`name="([^"]*)"`)
	inputPattern = regexp.MustCompile(`<input[^>]*>`)
)

func TestBagPage_CardInputsHaveNoName(t *testing.T) {
	body := renderString(t, bagView(bagFixture()))
	assertFrame(t, body)
	assertContains(t, body, `<div class="art-goods"><img src="/static/products/tee-black.png" alt="Black Tee (M)"></div>`, "Black Tee (M)", "Quantity 2", "$88.00", "Pay $88.00", `data-acquirer-base="/mock-acquirer"`,
		`data-session="cs_0123456789abcdef0123456789abcdef"`, `data-merchant="SHOP30000000001"`, `data-amount-minor="8800"`,
		`data-currency="USD"`, "Paying by card needs JavaScript. Turn it on to pay.", `<script src="/static/bag.js" defer></script>`)
	forms := formPattern.FindAllStringIndex(body, -1)
	for _, id := range []string{`id="card-number"`, `id="card-expiry"`} {
		at := strings.Index(body, id)
		if at < 0 {
			t.Fatalf("no %s", id)
		}
		for _, in := range inputPattern.FindAllString(body, -1) {
			if strings.Contains(in, id) && strings.Contains(in, "name=") {
				t.Errorf("card input has a name: %s", in)
			}
		}
		for _, f := range forms {
			if at > f[0] && at < f[1] {
				t.Errorf("%s sits inside a form", id)
			}
		}
	}
	var pay string
	for _, f := range formPattern.FindAllString(body, -1) {
		if strings.Contains(f, `action="/bag/pay"`) {
			pay = f
		}
	}
	var names []string
	for _, m := range namePattern.FindAllStringSubmatch(pay, -1) {
		names = append(names, m[1])
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"key", "token"}) {
		t.Fatalf("the pay form's named fields are %v, want key and token", names)
	}
}

func TestBagPage_AddressFormNamesOnlyTheAddressFields(t *testing.T) {
	b := bagFixture()
	b.Ship = checkout.Address{Name: "Ada <Lovelace>", LineOne: "1 Main St", City: "Springfield", State: "IL", PostalCode: "62701", Country: "US"}
	body := renderString(t, bagView(b))
	var ship string
	for _, f := range formPattern.FindAllString(body, -1) {
		if strings.Contains(f, `action="/bag/address"`) {
			ship = f
		}
	}
	var names []string
	for _, m := range namePattern.FindAllStringSubmatch(ship, -1) {
		names = append(names, m[1])
	}
	slices.Sort(names)
	if want := []string{"city", "country", "key", "line_one", "line_two", "name", "postal_code", "state"}; !slices.Equal(names, want) {
		t.Fatalf("the address form's named fields are %v, want %v", names, want)
	}
	assertContains(t, ship, `name="name" value="Ada &lt;Lovelace&gt;"`, `autocomplete="address-line1"`, `name="country" value="US"`)
	if empty := renderString(t, bagView(newBagPage(checkout.Session{}, ""))); strings.Contains(empty, "/bag/address") {
		t.Error("an empty bag shows the address form")
	}
}

func TestBagPage_NoKeyOrSecretInMarkup(t *testing.T) {
	h := pageHandler("")
	d := Deps{PageKey: []byte(testPageKey)}
	const pageID = "ps_0123456789abcdef0123456789abcdef"
	cookie := d.pageCookie(pageID)
	pages := map[string]string{"bag view": renderString(t, bagView(bagFixture()))}
	for _, path := range []string{"/bag", "/products/tee-black-m"} {
		_, body := get(t, h, path)
		pages[path] = body
	}
	for name, body := range pages {
		for what, secret := range map[string]string{
			"the page key": testPageKey, "the cookie": cookie.Value, "the page-session ID": pageID,
			"an acquirer key": "acquirer-key", "a payment token": "tok_",
		} {
			if strings.Contains(body, secret) {
				t.Errorf("%s shows %s", name, what)
			}
		}
		if strings.Contains(body, `name="token" value="`) && !strings.Contains(body, `name="token" value=""`) {
			t.Errorf("%s carries a token value", name)
		}
	}
}

func TestBagPage_CSP_FormActionSelf_ConnectOnlyAcquirer(t *testing.T) {
	csp := func(h http.Handler, path string) string {
		rec, _ := get(t, h, path)
		return rec.Header().Get("Content-Security-Policy")
	}
	mock := pageHandler("/mock-acquirer")
	for _, path := range []string{"/shop", "/products/tee-black-m", "/bag"} { // "/" shares secure() but reads the database
		got := csp(mock, path)
		if !strings.Contains(got, "form-action 'self'") || strings.Contains(got, "form-action 'none'") {
			t.Errorf("%s: %q", path, got)
		}
	}
	if got := csp(mock, "/bag"); !strings.Contains(got, "connect-src 'self';") {
		t.Errorf("mock /bag: %q, want connect-src 'self' only", got)
	}
	sim := pageHandler("http://localhost:8091")
	if got := csp(sim, "/bag"); !strings.Contains(got, "connect-src 'self' http://localhost:8091;") {
		t.Errorf("network-sim /bag: %q", got)
	}
	if got := csp(sim, "/shop"); strings.Contains(got, "8091") {
		t.Errorf("network-sim /shop names the acquirer: %q", got)
	}
}

func TestPageSession_GetNeverSetsCookie(t *testing.T) {
	h := pageHandler("")
	tampered := &http.Cookie{Name: "shop3_page", //nolint:gosec // a request cookie a test sends, not one the shop sets
		Value: "ps_0123456789abcdef0123456789abcdef." + strings.Repeat("0", 64)}
	for _, path := range []string{"/bag", "/bag/quote", "/products/tee-black-m"} {
		for _, c := range []*http.Cookie{nil, tampered} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			if c != nil {
				r.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code >= 500 || rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("GET %s (cookie %v): %d, Set-Cookie %q", path, c != nil, rec.Code, rec.Header().Get("Set-Cookie"))
			}
		}
	}
	if rec, body := get(t, h, "/bag/quote"); rec.Code != http.StatusConflict || !strings.Contains(body, `"not_ready"`) {
		t.Errorf("quote with no bag: %d %s", rec.Code, body)
	}
	_, body := get(t, h, "/bag")
	assertFrame(t, body)
	assertContains(t, body, "Your bag is empty.", `<a href="/bag">Bag (0)</a>`)
}

func TestBagRoutes_ExactPaths(t *testing.T) {
	h := pageHandler("")
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/bags", nil),
		httptest.NewRequest(http.MethodPost, "/bagx", nil),
		httptest.NewRequest(http.MethodGet, "/bag/other", nil),
		httptest.NewRequest(http.MethodPost, "/bag/quote", nil),
		httptest.NewRequest(http.MethodGet, "/bag/address", nil),
		httptest.NewRequest(http.MethodGet, "/mock-acquirer/v1/acquirer/payment_tokens", nil),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Body.String() != "api" {
			t.Errorf("%s %s = %q, want the API's answer", r.Method, r.URL.Path, rec.Body)
		}
	}
}

func TestBagQuote_Body(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 500, time.UTC)
	q := newQuote(checkout.Session{ID: "cs_1", MerchantID: "SHOP30000000001", TotalMinor: 8800, Currency: "usd"}, now)
	if q.Currency != "USD" || q.AmountMinor != 8800 || q.ExpiresAt != "2026-12-07T10:04:00Z" || q.MerchantID != "SHOP30000000001" || q.CheckoutSessionID != "cs_1" {
		t.Fatalf("%+v", q)
	}
}
