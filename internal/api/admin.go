package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// adminKey is the bearer key that guards the admin routes: ship, and the test hazards. It holds a hash, so a
// comparison never depends on the key's length. With no key set every request is refused.
type adminKey struct {
	hash [sha256.Size]byte
	set  bool
}

func newAdminKey(key string) adminKey {
	return adminKey{hash: sha256.Sum256([]byte(key)), set: key != ""}
}

func (a adminKey) authorized(r *http.Request) bool {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	sum := sha256.Sum256([]byte(token))
	return a.set && ok && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(sum[:], a.hash[:]) == 1
}

// require answers 401 and reports false unless the request carries the key.
func (a adminKey) require(w http.ResponseWriter, r *http.Request) bool {
	if a.authorized(r) {
		return true
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "unauthorized", "a valid admin key is required")
	return false
}
