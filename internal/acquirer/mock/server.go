// Package mock is the shop's built-in acquirer. It serves the acquirer contract (internal/api/acquirer.openapi.yaml)
// with fixed rules on a handful of test cards, so the shop runs with nothing else installed.
package mock

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/idempotency"
)

const (
	pathTokens         = "/v1/acquirer/payment_tokens" //nolint:gosec // a URL path, not a credential
	pathAuthorizations = "/v1/acquirer/authorizations"
	pathReversals      = "/v1/acquirer/reversals"
	pathCaptures       = "/v1/acquirer/captures"
	pathRefunds        = "/v1/acquirer/refunds"
	pathPayouts        = "/v1/acquirer/payouts"

	maxPayoutDays = 30 // the contract: to is at most 30 days after from

	callerPrefix = "mock:"
	maxBodyBytes = 1 << 20
	maxKeyLength = 255
	maxMinor     = 999_999_999_999 // ISO 8583 field 4 holds twelve digits
)

var (
	merchantIDPattern = regexp.MustCompile(`^\S(.*\S)?$`)
	currencyPattern   = regexp.MustCompile(`^[A-Z]{3}$`)
	lifecyclePattern  = regexp.MustCompile(`^[0-9]{15}$`)
	cardNumberPattern = regexp.MustCompile(`^[0-9]{12,19}$`)
	expiryPattern     = regexp.MustCompile(`^[0-9]{2}(0[1-9]|1[0-2])$`)
)

// Config names the one merchant the mock serves and the bearer key it accepts for that merchant.
type Config struct {
	MerchantID string
	APIKey     string
}

// Server holds what every operation shares.
type Server struct {
	cfg    Config
	keySum [sha256.Size]byte // a hash, so the comparison never depends on the key's length
	clock  clock.Clock
	pool   *pgxpool.Pool
	keys   *idempotency.Store
}

// New returns the handler for the contract's paths. Mount it under /mock-acquirer.
func New(pool *pgxpool.Pool, clk clock.Clock, cfg Config) http.Handler {
	s := &Server{cfg: cfg, keySum: sha256.Sum256([]byte(cfg.APIKey)), clock: clk, pool: pool, keys: idempotency.New(pool)}
	r := chi.NewRouter()
	r.Use(noStore)
	r.Post(pathTokens, s.sweptTokens(operation(s, pathTokens, false, s.validateToken, s.canonicalToken, s.createToken)))
	r.Post(pathAuthorizations, operation(s, pathAuthorizations, true, s.validateAuthorization, identity[authorizationRequest], s.authorize))
	r.Post(pathReversals, operation(s, pathReversals, true, validateReversal, identity[reversalRequest], s.reverse))
	r.Post(pathCaptures, operation(s, pathCaptures, true, validateCapture, identity[captureRequest], s.capture))
	r.Post(pathRefunds, operation(s, pathRefunds, true, validateRefund, identity[refundRequest], s.refund))
	r.Get(pathPayouts, s.payouts)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeReply(w, refuse(http.StatusNotFound, acquirer.CodeNotFound, "no such operation"))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeReply(w, refuse(http.StatusMethodNotAllowed, acquirer.CodeInvalidRequest, "operations are POST, except the payout list, a GET"))
	})
	return r
}

// payouts answers the payout list: the mock never pays a merchant, so the list is empty. It still checks the key and
// the range, so a client that works against the mock sends what network-sim accepts.
func (s *Server) payouts(w http.ResponseWriter, r *http.Request) {
	if !s.authenticated(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeReply(w, refuse(http.StatusUnauthorized, acquirer.CodeUnauthorized, "missing or unknown merchant API key"))
		return
	}
	from, errFrom := time.Parse(time.DateOnly, r.URL.Query().Get("from"))
	to, errTo := time.Parse(time.DateOnly, r.URL.Query().Get("to"))
	if errFrom != nil || errTo != nil || to.Before(from) || to.Sub(from) > maxPayoutDays*24*time.Hour {
		writeReply(w, badRequest("from and to are dates, to not before from and at most 30 days after it"))
		return
	}
	writeReply(w, mustReply(http.StatusOK, struct {
		Payouts []struct{} `json:"payouts"`
	}{Payouts: []struct{}{}}))
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func identity[T any](v T) any { return v }

// operation builds the handler of one POST. In order: the bearer key (401, merchant calls only), the
// Idempotency-Key header and the body (400), validate (403 or 422), and only then the key is claimed. canonical
// gives the value that is hashed to decide whether two bodies are the same request.
func operation[T any](s *Server, path string, authed bool,
	validate func(T) *idempotency.Reply, canonical func(T) any,
	run func(ctx context.Context, q *db.Queries, key string, req T) (idempotency.Reply, error)) http.HandlerFunc {
	route := "POST " + path
	return func(w http.ResponseWriter, r *http.Request) {
		if authed && !s.authenticated(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeReply(w, refuse(http.StatusUnauthorized, acquirer.CodeUnauthorized, "missing or unknown merchant API key"))
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if !validText(key) || len(key) == 0 || utf8.RuneCountInString(key) > maxKeyLength {
			writeReply(w, badRequest("Idempotency-Key must be 1 to 255 characters of text"))
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		var req T
		if err != nil || !decodeStrict(body, &req) {
			writeReply(w, badRequest("the body is not the JSON this operation takes"))
			return
		}
		if refusal := validate(req); refusal != nil {
			writeReply(w, *refusal)
			return
		}
		fingerprint, err := json.Marshal(canonical(req))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		sum := sha256.Sum256(fingerprint)
		reply, _, err := s.keys.Run(r.Context(), callerPrefix+s.cfg.MerchantID, route, key, sum[:],
			func(tx pgx.Tx) (idempotency.Reply, error) { return run(r.Context(), db.New(tx), key, req) })
		switch {
		case errors.Is(err, idempotency.ErrConflict):
			writeReply(w, refuse(http.StatusConflict, acquirer.CodeIdempotencyConflict, "the Idempotency-Key was used with a different request"))
		case err != nil:
			s.fail(w, r, err)
		default:
			writeReply(w, reply)
		}
	}
}

func (s *Server) authenticated(r *http.Request) bool {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	sum := sha256.Sum256([]byte(token))
	return ok && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(sum[:], s.keySum[:]) == 1
}

// fail answers an infrastructure error. Nothing was committed, so the contract's 503 applies: no reply is stored
// and the same call can be repeated.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "mock acquirer request failed", "path", r.URL.Path, "error", err)
	writeReply(w, refuse(http.StatusServiceUnavailable, acquirer.CodeUnavailable, "the acquirer could not finish, try again"))
}

// decodeStrict accepts exactly one JSON value with no field the contract does not name.
// shortcut: case-insensitive field names are accepted, tighten if network-sim parity is tested.
func decodeStrict(body []byte, into any) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(into) != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

// validText is what a Postgres text column takes: valid UTF-8 without NUL.
func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func validMerchantID(s string) bool {
	return validText(s) && utf8.RuneCountInString(s) <= 15 && merchantIDPattern.MatchString(s)
}

func validSessionID(s string) bool {
	return validText(s) && s != "" && utf8.RuneCountInString(s) <= 128
}

func validAmount(n int64) bool { return n >= 1 && n <= maxMinor }

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func refuse(status int, code, message string) idempotency.Reply {
	return mustReply(status, errorBody{Error: code, Message: message})
}

func badRequest(message string) idempotency.Reply {
	return refuse(http.StatusBadRequest, acquirer.CodeInvalidRequest, message)
}

func mustReply(status int, body any) idempotency.Reply {
	b, err := json.Marshal(body)
	if err != nil { // only plain structs of strings, numbers and times reach here
		panic(err)
	}
	return idempotency.Reply{Status: status, Body: append(b, '\n')}
}

func writeReply(w http.ResponseWriter, reply idempotency.Reply) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(reply.Status)
	_, _ = w.Write(reply.Body)
}
