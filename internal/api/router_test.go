package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakePinger struct {
	err      error
	calls    int
	deadline time.Time
	hasDL    bool
}

func (f *fakePinger) Ping(ctx context.Context) error {
	f.calls++
	f.deadline, f.hasDL = ctx.Deadline()
	return f.err
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz_ReturnsOK(t *testing.T) {
	p := &fakePinger{err: errors.New("down")}
	rec := get(NewRouter(p, nil, nil, nil, nil, nil, nil, nil), "/healthz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if p.calls != 0 {
		t.Fatal("healthz touched the database")
	}
}

func TestReadyz_OKWhenDatabaseAnswers(t *testing.T) {
	rec := get(NewRouter(&fakePinger{}, nil, nil, nil, nil, nil, nil, nil), "/readyz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestReadyz_503WhenDatabaseDown(t *testing.T) {
	rec := get(NewRouter(&fakePinger{err: errors.New("dial tcp: secret-host refused")}, nil, nil, nil, nil, nil, nil, nil), "/readyz")
	if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != `{"status":"unavailable"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-host") {
		t.Fatal("body leaks the error text")
	}
}

func TestReadyz_BoundsThePingWithADeadline(t *testing.T) {
	p := &fakePinger{}
	get(NewRouter(p, nil, nil, nil, nil, nil, nil, nil), "/readyz")
	if !p.hasDL || time.Until(p.deadline) > 2*time.Second {
		t.Fatalf("ping deadline missing or over 2s: has=%v", p.hasDL)
	}
}

func httptestDo(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}
