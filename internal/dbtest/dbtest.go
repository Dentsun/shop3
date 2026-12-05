// Package dbtest gives integration tests a migrated Postgres of their own.
package dbtest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/Dentsun/shop3/db/migrations"
)

// New starts a Postgres container, applies the migrations and returns a pool on it.
// The pool and the container are removed when the test ends.
func New(t *testing.T) *pgxpool.Pool { return NewWithMaxConns(t, 0) }

// NewWithMaxConns is New with a pool of at most n connections (0 keeps pgx's default), for tests that must show a
// request cannot exhaust a small pool. The migrations need one connection, so n is at least 2.
func NewWithMaxConns(t *testing.T, n int32) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:18.7-trixie",
		postgres.WithDatabase("shop3"), postgres.WithUsername("shop3"), postgres.WithPassword("shop3"), //nolint:gosec // throwaway test container
		postgres.BasicWaitStrategies())
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	if err != nil {
		t.Fatal(err)
	}
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	poolCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if n > 0 {
		poolCfg.MaxConns = n
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Concurrently runs fn n times and releases every call at once, so none finishes before the last has started.
func Concurrently(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}
