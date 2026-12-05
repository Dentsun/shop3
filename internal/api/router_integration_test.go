//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestReadyz_Integration_FollowsPostgres(t *testing.T) {
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:18.7-trixie",
		postgres.WithDatabase("shop3"), postgres.WithUsername("shop3"), postgres.WithPassword("shop3"),
		postgres.BasicWaitStrategies())
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	if err != nil {
		t.Fatal(err)
	}
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	router := NewRouter(pool, nil, nil, nil, nil, nil, nil, nil)

	if rec := get(router, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("with Postgres up: status %d, want 200", rec.Code)
	}
	stopTimeout := 10 * time.Second
	if err := ctr.Stop(ctx, &stopTimeout); err != nil {
		t.Fatal(err)
	}
	if rec := get(router, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("with Postgres stopped: status %d, want 503", rec.Code)
	}
}
