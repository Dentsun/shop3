package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func useTestTracer(t *testing.T) {
	t.Helper()
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })
}

func TestLogHandler_AddsTraceIDFromContext(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(newLogHandler(&buf))
	ctx, span := sdktrace.NewTracerProvider().Tracer("t").Start(context.Background(), "op")
	defer span.End()

	logger.InfoContext(ctx, "inside")
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["trace_id"] != span.SpanContext().TraceID().String() || line["span_id"] == nil {
		t.Fatalf("trace fields missing: %v", line)
	}

	buf.Reset()
	logger.Info("outside")
	if bytes.Contains(buf.Bytes(), []byte("trace_id")) {
		t.Fatalf("trace_id without a span: %s", buf.String())
	}
}

func TestMiddleware_ContinuesIncomingTraceparent(t *testing.T) {
	useTestTracer(t)
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	var seen trace.TraceID
	h := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = trace.SpanContextFromContext(r.Context()).TraceID()
	}))
	req := httptest.NewRequest(http.MethodGet, "/v1/products", nil)
	req.Header.Set("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen.String() != traceID {
		t.Fatalf("handler saw trace %s, want %s", seen, traceID)
	}
}

func TestMiddleware_SkipsHealthProbes(t *testing.T) {
	useTestTracer(t)
	var valid = map[string]bool{}
	h := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		valid[r.URL.Path] = trace.SpanContextFromContext(r.Context()).IsValid()
	}))
	for _, path := range []string{"/healthz", "/readyz", "/v1/products"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if valid["/healthz"] || valid["/readyz"] || !valid["/v1/products"] {
		t.Fatalf("probe tracing wrong: %v", valid)
	}
}
