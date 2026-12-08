package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
)

// pageCookieName carries the page session (ADR 0037) as <id>.<HMAC-SHA-256 of the id, keyed with the page key>.
const pageCookieName = "shop3_page"

var pageIDPattern = regexp.MustCompile(`^ps_[0-9a-f]{32}$`)

func (d Deps) pageMAC(id string) string {
	m := hmac.New(sha256.New, d.PageKey)
	m.Write([]byte(id))
	return hex.EncodeToString(m.Sum(nil))
}

// pageCookie is the cookie that carries id. Secure follows the shop's public URL, never the request: the hosted
// shop sits behind a proxy that ends TLS.
func (d Deps) pageCookie(id string) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure follows the public URL's scheme: behind the TLS-ending proxy the request is plain http
		Name: pageCookieName, Value: id + "." + d.pageMAC(id),
		Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: d.SecureCookie,
	}
}

// pageID returns the request's page-session ID when its cookie carries a good signature. A missing, malformed or
// tampered cookie, or a handler with no page key, is no session.
func (d Deps) pageID(r *http.Request) (string, bool) {
	if len(d.PageKey) == 0 {
		return "", false
	}
	c, err := r.Cookie(pageCookieName)
	if err != nil {
		return "", false
	}
	id, mac, ok := strings.Cut(c.Value, ".")
	if !ok || !pageIDPattern.MatchString(id) || !hmac.Equal([]byte(mac), []byte(d.pageMAC(id))) {
		return "", false
	}
	return id, true
}
