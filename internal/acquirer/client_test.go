package acquirer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const testKey = "client-test-key-not-a-secret-0000" //nolint:gosec // throwaway test value

var authRequest = AuthRequest{Token: "pt_secret_token_value_0123456789abcdef", MerchantID: "SHOP30000000001", SessionID: "cs_1", AmountMinor: 3500, Currency: "USD", Key: "cs_1:1"}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func newClient(t *testing.T, h http.HandlerFunc) Acquirer {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewHTTP("mock", srv.URL, testKey, srv.Client())
}

func TestClient_SendsContractRequest(t *testing.T) {
	prev := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
	ctx, span := sdktrace.NewTracerProvider().Tracer("t").Start(context.Background(), "op")
	defer span.End()

	var got *http.Request
	var body map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_ = json.NewDecoder(r.Body).Decode(&body)
		reply(200, `{"approved":true,"response_code":"00","approval_code":"AB12CD","lifecycle_id":"202612050000001"}`)(w, r)
	})
	res, err := c.Authorize(ctx, authRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Approved || res.ResponseCode != "00" || res.ApprovalCode != "AB12CD" || res.LifecycleID != "202612050000001" {
		t.Fatalf("%+v", res)
	}
	if got.URL.Path != "/v1/acquirer/authorizations" || got.Header.Get("Authorization") != "Bearer "+testKey || got.Header.Get("Idempotency-Key") != "cs_1:1" {
		t.Fatalf("%s %v", got.URL.Path, got.Header)
	}
	if !strings.Contains(got.Header.Get("Traceparent"), span.SpanContext().TraceID().String()) {
		t.Fatalf("traceparent %q", got.Header.Get("Traceparent"))
	}
	want := map[string]any{"token": authRequest.Token, "merchant_id": "SHOP30000000001", "checkout_session_id": "cs_1", "amount_minor": float64(3500), "currency": "USD"}
	if len(body) != len(want) {
		t.Fatalf("body %v", body)
	}
	for k, v := range want {
		if body[k] != v {
			t.Fatalf("body[%s] = %v, want %v", k, body[k], v)
		}
	}
}

func TestClient_DeclineIsAResultNotAnError(t *testing.T) {
	c := newClient(t, reply(200, `{"approved":false,"response_code":"91","lifecycle_id":"202612050000002"}`))
	res, err := c.Authorize(context.Background(), authRequest)
	if err != nil || res.Approved || res.ResponseCode != "91" {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestClient_OtherOperations(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		switch r.URL.Path {
		case "/v1/acquirer/reversals":
			reply(200, `{"response_code":"00"}`)(w, r)
		case "/v1/acquirer/captures":
			reply(201, `{"capture_id":"cap_1","business_date":"2026-12-05"}`)(w, r)
		default:
			reply(201, `{"refund_id":"ref_1","business_date":"2026-12-05"}`)(w, r)
		}
	})
	ctx := context.Background()
	if err := c.Reverse(ctx, "202612050000001", "k1"); err != nil {
		t.Fatal(err)
	}
	cap, err := c.Capture(ctx, "202612050000001", 3500, true, "ord_1")
	if err != nil || cap.CaptureID != "cap_1" || cap.BusinessDate != "2026-12-05" {
		t.Fatalf("%+v, %v", cap, err)
	}
	ref, err := c.Refund(ctx, "202612050000001", 100, "k3")
	if err != nil || ref.RefundID != "ref_1" {
		t.Fatalf("%+v, %v", ref, err)
	}
	if strings.Join(paths, " ") != "/v1/acquirer/reversals /v1/acquirer/captures /v1/acquirer/refunds" {
		t.Fatal(paths)
	}
	if bodies[1]["final"] != true || bodies[1]["amount_minor"] != float64(3500) || bodies[2]["amount_minor"] != float64(100) {
		t.Fatalf("%v", bodies)
	}
}

func TestClient_MapsContractErrors(t *testing.T) {
	const marker = "BODYMARKER"
	tests := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{"token rejected", 422, `{"error":"token_rejected","message":"` + marker + `"}`, CodeTokenRejected},
		{"idempotency conflict", 409, `{"error":"idempotency_conflict","message":"` + marker + `"}`, CodeIdempotencyConflict},
		{"not found", 404, `{"error":"not_found","message":"` + marker + `"}`, CodeNotFound},
		{"unauthorized", 401, `{"error":"unauthorized","message":"` + marker + `"}`, CodeUnauthorized},
		{"merchant mismatch", 403, `{"error":"merchant_mismatch","message":"` + marker + `"}`, CodeMerchantMismatch},
		{"invalid request", 400, `{"error":"invalid_request","message":"` + marker + `"}`, CodeInvalidRequest},
		{"unavailable", 503, `{"error":"acquirer_unavailable","message":"` + marker + `"}`, CodeUnavailable},
		{"rate limited", 429, `{"error":"rate_limited","message":"` + marker + `"}`, CodeUnavailable},
		{"server error with no contract body", 500, marker, CodeUnavailable},
		{"client error with no contract body", 400, marker, CodeUnavailable},
		{"approval that is not JSON", 200, marker, CodeUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, reply(tc.status, tc.body))
			_, err := c.Authorize(context.Background(), authRequest)
			var e *Error
			if !errors.As(err, &e) || e.Code != tc.wantCode {
				t.Fatalf("got %v, want code %s", err, tc.wantCode)
			}
			for _, secret := range []string{marker, "127.0.0.1", authRequest.Token, testKey} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error text carries %q: %v", secret, err)
				}
			}
		})
	}
}

func TestClient_TransportFailureIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(reply(200, `{}`))
	c := NewHTTP("mock", srv.URL, testKey, srv.Client())
	srv.Close()
	_, err := c.Authorize(context.Background(), authRequest)
	if !IsCode(err, CodeUnavailable) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("got %v", err)
	}
}

func TestClient_DeadlineIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		reply(200, `{}`)(w, r)
	})
	t.Cleanup(func() { close(release) }) // runs before the server's Close, which waits for this handler
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Authorize(ctx, authRequest); !IsCode(err, CodeUnavailable) {
		t.Fatalf("got %v", err)
	}
	if err := c.Reverse(ctx, "202612050000001", "k"); !IsCode(err, CodeUnavailable) {
		t.Fatalf("got %v", err)
	}
}

func TestInProcess_ServesTheHandlerWithTheRequestContext(t *testing.T) {
	type ctxKey struct{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(ctxKey{}) != "carried" || r.URL.Path != "/v1/acquirer/reversals" {
			t.Errorf("path %s, context value %v", r.URL.Path, r.Context().Value(ctxKey{}))
		}
		reply(200, `{"response_code":"00"}`)(w, r)
	})
	c := NewHTTP("mock", "http://mock.invalid", testKey, &http.Client{Transport: InProcess(h)})
	if err := c.Reverse(context.WithValue(context.Background(), ctxKey{}, "carried"), "202612050000001", "k"); err != nil {
		t.Fatal(err)
	}
}

func TestClient_PayoutsIsAKeylessGetOfTheDateRange(t *testing.T) {
	var got *http.Request
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		reply(200, `{"payouts":[{"business_date":"2026-12-05","status":"confirmed","currency":"USD","captures_minor":10000,"refunds_minor":0,
			"interchange_minor":180,"fee_minor":50,"payout_minor":9770,"payout_address":"0x90F79bf6EB2c4f870365E785982E1f101E93b906",
			"tx_hash":"0x5c504ed432cb51138bcf09aa5e8a410dd4a1e204ef84bfed1be16dfba1b22060","capture_lifecycle_ids":["202612050000042"],"refund_lifecycle_ids":[]}]}`)(w, r)
	})
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	out, err := c.Payouts(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/v1/acquirer/payouts" || got.URL.RawQuery != "from=2026-12-01&to=2026-12-07" {
		t.Fatalf("%s %s?%s", got.Method, got.URL.Path, got.URL.RawQuery)
	}
	if got.Header.Get("Authorization") != "Bearer "+testKey || got.Header.Get("Idempotency-Key") != "" {
		t.Fatalf("a read carries the key and no Idempotency-Key: %v", got.Header)
	}
	want := Payout{BusinessDate: "2026-12-05", Status: PayoutConfirmed, Currency: "USD", PayoutMinor: 9770,
		TxHash: "0x5c504ed432cb51138bcf09aa5e8a410dd4a1e204ef84bfed1be16dfba1b22060", CaptureLifecycleIDs: []string{"202612050000042"}}
	if len(out) != 1 || out[0].BusinessDate != want.BusinessDate || out[0].Status != want.Status || out[0].Currency != want.Currency ||
		out[0].PayoutMinor != want.PayoutMinor || out[0].TxHash != want.TxHash || len(out[0].CaptureLifecycleIDs) != 1 || out[0].CaptureLifecycleIDs[0] != "202612050000042" {
		t.Fatalf("%+v", out)
	}
}

func TestClient_PayoutsOnAnOlderAcquirerIsErrNoPayouts(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"a bare 404":         http.NotFound,
		"the contract's 404": reply(404, `{"error":"not_found","message":"no such operation"}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newClient(t, h).Payouts(context.Background(), time.Now(), time.Now())
			if !errors.Is(err, ErrNoPayouts) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestClient_PayoutsRefusalsAndOutagesKeepTheirCodes(t *testing.T) {
	_, err := newClient(t, reply(401, `{"error":"unauthorized","message":"x"}`)).Payouts(context.Background(), time.Now(), time.Now())
	if !IsCode(err, CodeUnauthorized) {
		t.Fatalf("%v", err)
	}
	_, err = newClient(t, reply(503, `{"error":"acquirer_unavailable","message":"x"}`)).Payouts(context.Background(), time.Now(), time.Now())
	if !IsCode(err, CodeUnavailable) {
		t.Fatalf("%v", err)
	}
}
