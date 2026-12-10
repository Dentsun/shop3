package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
)

const (
	maxBodyBytes     = 1 << 20
	maxKeyLength     = 255
	openCaller       = "open"
	callerHashLength = 16
)

type callerKey struct{}

// Checkout serves the /checkout_sessions routes. It implements the generated ServerInterface.
type Checkout struct {
	sessions *checkout.Service
	payments *orders.Service
	db       *pgxpool.Pool
	keys     *idempotency.Store
	apiKeys  [][sha256.Size]byte // hashes, so a comparison never depends on a key's length
}

// NewCheckout returns the checkout handlers. With no apiKeys the routes are open.
func NewCheckout(sessions *checkout.Service, payments *orders.Service, pool *pgxpool.Pool, apiKeys []string) *Checkout {
	c := &Checkout{sessions: sessions, payments: payments, db: pool, keys: idempotency.New(pool)}
	for _, k := range apiKeys {
		c.apiKeys = append(c.apiKeys, sha256.Sum256([]byte(k)))
	}
	return c
}

func (c *Checkout) mount(r chi.Router) {
	// The middleware runs before the generated wrapper binds parameters, so an unauthenticated call is 401 whatever
	// else is wrong with it.
	r.Group(func(g chi.Router) {
		g.Use(limitBody, c.authenticate, requireVersion)
		HandlerWithOptions(c, ChiServerOptions{BaseRouter: g, ErrorHandlerFunc: bindingError})
	})
}

// CreateCheckoutSession implements ServerInterface.
func (c *Checkout) CreateCheckoutSession(w http.ResponseWriter, r *http.Request, p CreateCheckoutSessionParams) {
	body, ok := readBody(w, r, acpRefusals)
	if !ok {
		return
	}
	var req CheckoutSessionCreateRequest
	if !decode(w, body, &req) {
		return
	}
	if req.Currency != nil && !strings.EqualFold(*req.Currency, "usd") {
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_currency", "only usd is sold", "$.currency"))
		return
	}
	c.mutate(w, r, p.IdempotencyKey, body, func(tx pgx.Tx) (idempotency.Reply, error) {
		s, err := c.sessions.Create(r.Context(), tx, inputs(req.LineItems))
		return sessionReply(http.StatusCreated, s, err)
	})
}

// UpdateCheckoutSession implements ServerInterface.
func (c *Checkout) UpdateCheckoutSession(w http.ResponseWriter, r *http.Request, id CheckoutSessionID, p UpdateCheckoutSessionParams) {
	if !validSessionID(w, id) {
		return
	}
	body, ok := readBody(w, r, acpRefusals)
	if !ok {
		return
	}
	// Decoded straight into the checkout types: their JSON names are ACP's, as openapi.yaml lists them.
	var req struct {
		LineItems          *[]CheckoutItemRequest `json:"line_items"`
		Buyer              *checkout.Buyer        `json:"buyer"`
		FulfillmentDetails *struct {
			Address *checkout.Address `json:"address"`
		} `json:"fulfillment_details"`
	}
	if !decode(w, body, &req) {
		return
	}
	var addr *checkout.Address
	if req.FulfillmentDetails != nil {
		addr = req.FulfillmentDetails.Address
	}
	if req.LineItems == nil && req.Buyer == nil && addr == nil {
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_request", "send line_items, buyer or fulfillment_details.address", "$"))
		return
	}
	c.mutate(w, r, p.IdempotencyKey, body, func(tx pgx.Tx) (idempotency.Reply, error) {
		var s checkout.Session
		var err error
		if req.Buyer != nil || addr != nil {
			s, err = c.sessions.SetShipTo(r.Context(), tx, id, req.Buyer, addr)
		}
		if err == nil && req.LineItems != nil {
			s, err = c.sessions.Update(r.Context(), tx, id, inputs(*req.LineItems))
		}
		return sessionReply(http.StatusOK, s, err)
	})
}

// CancelCheckoutSession implements ServerInterface.
func (c *Checkout) CancelCheckoutSession(w http.ResponseWriter, r *http.Request, id CheckoutSessionID, p CancelCheckoutSessionParams) {
	if !validSessionID(w, id) {
		return
	}
	body, ok := readBody(w, r, acpRefusals)
	if !ok {
		return
	}
	c.mutate(w, r, p.IdempotencyKey, body, func(tx pgx.Tx) (idempotency.Reply, error) {
		s, err := c.sessions.Cancel(r.Context(), tx, id)
		return sessionReply(http.StatusOK, s, err)
	})
}

// GetCheckoutSession implements ServerInterface.
func (c *Checkout) GetCheckoutSession(w http.ResponseWriter, r *http.Request, id CheckoutSessionID, _ GetCheckoutSessionParams) {
	s, err := c.sessions.Read(r.Context(), c.db, id)
	reply, err := sessionReply(http.StatusOK, s, err)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeReply(w, reply, false)
}

// validSessionID answers 404 for a malformed ID, so it never reaches the idempotency claim or a text column.
func validSessionID(w http.ResponseWriter, id string) bool {
	if checkout.ValidID(id) {
		return true
	}
	reply, _ := sessionReply(0, checkout.Session{}, checkout.ErrNotFound)
	writeReply(w, reply, false)
	return false
}

// mutate runs fn once per (caller, path, key), however often and however concurrently the request arrives.
// Two requests are the same when their bodies are byte for byte equal.
func (c *Checkout) mutate(w http.ResponseWriter, r *http.Request, key string, body []byte, fn func(pgx.Tx) (idempotency.Reply, error)) {
	if !validKey(w, key, acpRefusals) {
		return
	}
	sum := sha256.Sum256(body)
	runOnce(w, r, c.keys, caller(r), key, sum[:], fn, acpRefusals)
}

// refusals writes one route family's errors: ACP's shape on /checkout_sessions, the shop's own on /v1.
type refusals struct {
	refuse func(w http.ResponseWriter, status int, code, message string)
	fail   func(w http.ResponseWriter, r *http.Request, err error)
}

var acpRefusals = refusals{
	refuse: func(w http.ResponseWriter, status int, code, message string) {
		writeACPError(w, status, invalidRequest(code, message, ""))
	},
	fail: serverError,
}

// validKey answers 400 for an Idempotency-Key that is missing, too long or not text a Postgres column takes.
func validKey(w http.ResponseWriter, key string, rf refusals) bool {
	switch l := utf8.RuneCountInString(key); {
	case !utf8.ValidString(key) || strings.ContainsRune(key, 0): // Postgres text columns reject both
		rf.refuse(w, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key must be valid text without NUL")
	case l == 0:
		rf.refuse(w, http.StatusBadRequest, "idempotency_key_required", "Idempotency-Key header is required")
	case l > maxKeyLength:
		rf.refuse(w, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key must be at most 255 characters")
	default:
		return true
	}
	return false
}

func caller(r *http.Request) string {
	c, _ := r.Context().Value(callerKey{}).(string)
	return c
}

// runOnce claims the key, runs fn and writes its reply, stored or replayed. fingerprint identifies the request.
func runOnce(w http.ResponseWriter, r *http.Request, keys *idempotency.Store, caller, key string, fingerprint []byte,
	fn func(pgx.Tx) (idempotency.Reply, error), rf refusals) {
	if reply, replayed, ok := claimOnce(w, r, keys, caller, key, fingerprint, fn, rf); ok {
		writeReply(w, reply, replayed)
	}
}

// claimOnce is runOnce up to the write: it answers a conflict or a failure itself and reports false, and
// otherwise returns the reply, sparing the caller a step that must happen after the commit and before the reply.
func claimOnce(w http.ResponseWriter, r *http.Request, keys *idempotency.Store, caller, key string, fingerprint []byte,
	fn func(pgx.Tx) (idempotency.Reply, error), rf refusals) (reply idempotency.Reply, replayed, ok bool) {
	reply, replayed, err := keys.Run(r.Context(), caller, r.Method+" "+r.URL.Path, key, fingerprint, fn)
	if !claimed(w, r, key, err, rf) {
		return idempotency.Reply{}, false, false
	}
	return reply, replayed, true
}

// claimed answers a failed claim (a conflict or an error) and reports false; after a good one it sets the
// Idempotency-Key reply header and reports true.
func claimed(w http.ResponseWriter, r *http.Request, key string, err error, rf refusals) bool {
	switch {
	case errors.Is(err, idempotency.ErrConflict):
		rf.refuse(w, http.StatusUnprocessableEntity, "idempotency_conflict", "Idempotency-Key has already been used with a different request body")
	case err != nil:
		rf.fail(w, r, err)
	default:
		w.Header().Set("Idempotency-Key", key)
		return true
	}
	return false
}

// sessionReply turns a service result into a reply. A client error becomes a non-2xx reply, which the idempotency
// store never keeps; anything else is returned as an error.
func sessionReply(status int, s checkout.Session, err error) (idempotency.Reply, error) {
	var input *checkout.InputError
	switch {
	case err == nil:
		return jsonReply(status, SessionBody(s))
	case errors.Is(err, checkout.ErrNotFound):
		return jsonReply(http.StatusNotFound, invalidRequest("not_found", "no such checkout session", ""))
	case errors.As(err, &input):
		return jsonReply(http.StatusBadRequest, invalidRequest("invalid_request", input.Message, input.Param))
	case errors.Is(err, checkout.ErrNotOpen):
		return jsonReply(http.StatusConflict, invalidRequest("session_not_open", "the session is completed, canceled or expired", ""))
	case errors.Is(err, checkout.ErrNotCancelable):
		return jsonReply(http.StatusMethodNotAllowed, invalidRequest("not_cancelable", "the session has completed and cannot be canceled", ""))
	}
	return idempotency.Reply{}, err
}

func jsonReply(status int, body any) (idempotency.Reply, error) {
	b, err := json.Marshal(body)
	return idempotency.Reply{Status: status, Body: append(b, '\n')}, err
}

func writeReply(w http.ResponseWriter, reply idempotency.Reply, replayed bool) {
	w.Header().Set("Content-Type", "application/json")
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	if reply.Status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", http.MethodGet)
	}
	if reply.Status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(reply.Status)
	_, _ = w.Write(reply.Body)
}

func serverError(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "checkout request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeACPError(w, http.StatusInternalServerError,
		Error{Type: ProcessingError, Code: "internal_error", Message: "the shop could not answer; try again"})
}

func invalidRequest(code, message, param string) Error {
	e := Error{Type: InvalidRequest, Code: code, Message: message}
	if param != "" {
		e.Param = &param
	}
	return e
}

func writeACPError(w http.ResponseWriter, status int, e Error) {
	reply, _ := jsonReply(status, e)
	writeReply(w, reply, false)
}

func inputs(items []CheckoutItemRequest) []checkout.ItemInput {
	out := make([]checkout.ItemInput, 0, len(items))
	for _, it := range items {
		qty := 1
		if it.Quantity != nil {
			qty = *it.Quantity
		}
		out = append(out, checkout.ItemInput{ProductID: it.Id, Quantity: qty})
	}
	return out
}

// readBody reads the whole body, which is also what the idempotency fingerprint covers.
func readBody(w http.ResponseWriter, r *http.Request, rf refusals) ([]byte, bool) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			rf.refuse(w, http.StatusRequestEntityTooLarge, "request_too_large", "the request body is over 1 MiB")
		} else {
			rf.refuse(w, http.StatusBadRequest, "invalid_request", "the request body could not be read")
		}
		return nil, false
	}
	return body, true
}

// decode parses a JSON body. Unknown fields are ignored: ACP agents send fields this shop does not use.
func decode(w http.ResponseWriter, body []byte, into any) bool {
	if err := json.Unmarshal(body, into); err != nil {
		writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_json", "the request body is not valid JSON for this route", ""))
		return false
	}
	return true
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// authenticate checks the bearer key when keys are configured, and puts the caller's identity in the context:
// "open", or a prefix of the key's hash, never the key.
func (c *Checkout) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller := openCaller
		if len(c.apiKeys) > 0 {
			scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
			ok = ok && strings.EqualFold(scheme, "Bearer")
			sum := sha256.Sum256([]byte(token))
			matched := false
			for _, k := range c.apiKeys { // no early exit: time does not reveal which key matched
				if subtle.ConstantTimeCompare(sum[:], k[:]) == 1 {
					matched = true
				}
			}
			if !ok || !matched {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeACPError(w, http.StatusUnauthorized, invalidRequest("unauthorized", "a valid bearer API key is required", ""))
				return
			}
			caller = "key:" + hex.EncodeToString(sum[:callerHashLength])
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	})
}

// requireVersion refuses a request whose API-Version is not the one the shop follows.
func requireVersion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("API-Version")
		if got != acpVersion {
			code, msg := "unsupported_api_version", "API-Version "+got+" is not supported"
			if got == "" {
				code, msg = "missing_api_version", "API-Version header is required"
			}
			e := invalidRequest(code, msg, "")
			e.SupportedVersions = &[]string{acpVersion}
			writeACPError(w, http.StatusBadRequest, e)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bindingError answers the generated wrapper's parameter errors in ACP's error shape.
func bindingError(w http.ResponseWriter, _ *http.Request, err error) {
	var missing *RequiredHeaderError
	var empty *InvalidParamFormatError // the binder reports a header that is present but empty this way
	if (errors.As(err, &missing) && missing.ParamName == "Idempotency-Key") ||
		(errors.As(err, &empty) && empty.ParamName == "Idempotency-Key") {
		writeACPError(w, http.StatusBadRequest, invalidRequest("idempotency_key_required", "Idempotency-Key header is required", ""))
		return
	}
	writeACPError(w, http.StatusBadRequest, invalidRequest("invalid_request", "a request parameter is missing or malformed", ""))
}
