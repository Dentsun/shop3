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

func TestLogHandler_KeepsTraceIDOnDerivedLoggers(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(newLogHandler(&buf))
	ctx, span := sdktrace.NewTracerProvider().Tracer("t").Start(context.Background(), "op")
	defer span.End()
	want := span.SpanContext().TraceID().String()

	logger.With("k", "v").InfoContext(ctx, "with")
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["trace_id"] != want {
		t.Fatalf("trace_id missing after With: %v", line)
	}

	buf.Reset()
	logger.WithGroup("g").InfoContext(ctx, "grouped", "a", 1)
	line = nil
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	group, _ := line["g"].(map[string]any)
	if group["trace_id"] != want {
		t.Fatalf("trace_id missing inside the group: %v", line)
	}
}

func TestSetup_WiresPropagatorForMiddleware(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	prevTP, prevProp, prevLog := otel.GetTracerProvider(), otel.GetTextMapPropagator(), slog.Default()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
		slog.SetDefault(prevLog)
	})
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())

	shutdown, err := Setup(context.Background(), "shop3-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(context.Background()) }()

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
