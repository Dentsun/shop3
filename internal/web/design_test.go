package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
)

var (
	linkTagPattern = regexp.MustCompile(`<link [^>]*>`)
	hrefPattern    = regexp.MustCompile(`href="([^"]*)"`)
	cssURLPattern  = regexp.MustCompile(`url\(([^)]*)\)`)
	shopBlock      = regexp.MustCompile(`(?s):root\[data-theme="shop"\] \{.*?\n\}`)
)

// Every page, the stylesheets and the fonts come from the shop itself: the Content-Security-Policy allows no other
// origin and no inline style, so a Google Fonts link or a style attribute would fail in the browser, not in a test.
func TestDesign_PagesLinkOnlySelfHostedFonts(t *testing.T) {
	h := newHandler()
	ps, _ := fixture().Search(context.Background(), catalog.Filter{})
	order, err := newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: "paid", TotalMinor: cents(7000),
		Items: []byte(`[{"id":"li_1","product_id":"tee-black-m","name":"Black Tee (M)","image":"/static/products/tee-black.png","unit_amount":3500,"quantity":2}]`)})
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{
		"home":  renderString(t, homeView(newHomePage(ps, nil))),
		"bag":   renderString(t, bagView(bagFixture())),
		"order": renderString(t, orderView(order)),
	}
	for _, path := range []string{"/shop?kind=goods", "/shop?kind=nfts", "/products/tee-black-m", "/products/cat-03"} {
		rec, body := get(t, h, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		pages[path] = body
	}

	for name, body := range pages {
		links := linkTagPattern.FindAllString(body, -1)
		if len(links) == 0 {
			t.Errorf("%s: no <link> tags", name)
		}
		for _, link := range links {
			if m := hrefPattern.FindStringSubmatch(link); m == nil || !strings.HasPrefix(m[1], "/static/") {
				t.Errorf("%s: %s is not served by the shop", name, link)
			}
		}
		for _, banned := range []string{"fonts.googleapis.com", "fonts.gstatic.com", "@import", "style=", "<style"} {
			if strings.Contains(body, banned) {
				t.Errorf("%s: page contains %q", name, banned)
			}
		}
	}

	for _, sheet := range []string{"/static/tokens.css", "/static/style.css"} {
		css := staticFile(t, h, sheet)
		for _, banned := range []string{"http:", "https:", "@import"} {
			if strings.Contains(css, banned) {
				t.Errorf("%s contains %q", sheet, banned)
			}
		}
		for _, m := range cssURLPattern.FindAllStringSubmatch(css, -1) {
			if strings.Contains(m[1], "//") {
				t.Errorf("%s: url(%s) points at another origin", sheet, m[1])
			}
		}
	}

	fonts := cssURLPattern.FindAllStringSubmatch(staticFile(t, h, "/static/tokens.css"), -1)
	if len(fonts) == 0 {
		t.Fatal("tokens.css declares no font file")
	}
	for _, m := range fonts {
		src := strings.Trim(m[1], `"`)
		if !strings.HasPrefix(src, "fonts/") || !strings.HasSuffix(src, ".woff2") {
			t.Errorf("tokens.css: url(%s) is not a vendored woff2 font", m[1])
			continue
		}
		if rec, _ := get(t, h, "/static/"+src); rec.Code != http.StatusOK {
			t.Errorf("GET /static/%s: %d", src, rec.Code)
		}
	}
}

// The shop theme is flat (ADR 0052): no glass, no translucent well behind a picture, and one control height and
// radius set once in the shop's token block.
func TestDesign_ShopThemeIsFlat(t *testing.T) {
	h := newHandler()
	style := staticFile(t, h, "/static/style.css")
	for _, banned := range []string{"backdrop-filter", "var(--glass", "var(--well)"} {
		if strings.Contains(style, banned) {
			t.Errorf("style.css uses %q", banned)
		}
	}
	for _, selector := range []string{".btn", ".btn-outline", ".field input"} {
		rule := ruleBody(style, selector)
		if rule == "" {
			t.Errorf("style.css has no %q rule", selector)
			continue
		}
		for _, want := range []string{"var(--control-height)", "var(--control-radius)"} {
			if !strings.Contains(rule, want) {
				t.Errorf("%s does not use %s: %s", selector, want, rule)
			}
		}
	}

	shop := shopBlock.FindString(staticFile(t, h, "/static/tokens.css"))
	if shop == "" {
		t.Fatal("tokens.css has no shop theme block")
	}
	assertContains(t, shop, "--control-height: 44px;", "--control-radius: 0px;")
}

func staticFile(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rec, body := get(t, h, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", path, rec.Code)
	}
	return body
}

// ruleBody is the declarations of the rule whose selector list is exactly selector, so ".btn" never matches
// ".btn:disabled" or ".btn-outline".
func ruleBody(css, selector string) string {
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(selector) + ` \{([^}]*)\}`).FindStringSubmatch(css)
	if m == nil {
		return ""
	}
	return m[1]
}
