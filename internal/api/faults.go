package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/idempotency"
)

// Faults serves the test hazard routes (ADR 0028, ADR 0031). The switches are in memory, so a claim that rolls
// back cannot undo one: the PUT applies its change only after the claim has committed, and never on a replay.
type Faults struct {
	switches *faults.Switches
	keys     *idempotency.Store
	admin    adminKey
}

func (f *Faults) mount(r chi.Router) {
	r.Get("/v1/faults", f.get)
	r.With(limitBody).Put("/v1/faults", f.put)
}

func (f *Faults) get(w http.ResponseWriter, r *http.Request) {
	if f.admin.require(w, r) {
		writeJSON(w, http.StatusOK, f.switches.State())
	}
}

// put sets the switches its body names and answers with all four. The body is a JSON object with any of
// injection_item, wrong_payee, price_bump and acquirer_timeout as booleans; the others stay as they are.
func (f *Faults) put(w http.ResponseWriter, r *http.Request) {
	if !f.admin.require(w, r) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !validKey(w, key, shopRefusals) {
		return
	}
	body, ok := readBody(w, r, shopRefusals)
	if !ok {
		return
	}
	var u faults.Update
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil || dec.More() || bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		writeError(w, http.StatusBadRequest, "invalid_request",
			`the body must be a JSON object of booleans named injection_item, wrong_payee, price_bump or acquirer_timeout`)
		return
	}
	sum := sha256.Sum256(body)
	reply, replayed, ok := claimOnce(w, r, f.keys, adminCaller, key, sum[:], func(pgx.Tx) (idempotency.Reply, error) {
		return jsonReply(http.StatusOK, f.switches.State().With(u))
	}, shopRefusals)
	if !ok {
		return
	}
	if !replayed {
		f.switches.Apply(u)
	}
	writeReply(w, reply, replayed)
}
