//go:build integration

package idempotency_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/idempotency"
)

var fp = []byte("body-a")

func replyOf(status int, body string) idempotency.Reply {
	return idempotency.Reply{Status: status, Body: []byte(body)}
}

func TestRun(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	store := idempotency.New(pool)

	t.Run("duplicate replays the stored reply and runs once", func(t *testing.T) {
		var calls atomic.Int32
		fn := func(pgx.Tx) (idempotency.Reply, error) {
			calls.Add(1)
			return replyOf(http.StatusCreated, `{"n":1}`), nil
		}
		first, replayed, err := store.Run(ctx, "c", "POST /x", "dup", fp, fn)
		if err != nil || replayed || first.Status != 201 {
			t.Fatalf("first: %+v replayed=%v err=%v", first, replayed, err)
		}
		second, replayed, err := store.Run(ctx, "c", "POST /x", "dup", fp, fn)
		if err != nil || !replayed || second.Status != 201 || string(second.Body) != `{"n":1}` {
			t.Fatalf("second: %+v replayed=%v err=%v", second, replayed, err)
		}
		if calls.Load() != 1 {
			t.Fatalf("fn ran %d times", calls.Load())
		}
	})

	t.Run("same key with another body is a conflict", func(t *testing.T) {
		ok := func(pgx.Tx) (idempotency.Reply, error) { return replyOf(200, `{}`), nil }
		if _, _, err := store.Run(ctx, "c", "POST /x", "conflict", fp, ok); err != nil {
			t.Fatal(err)
		}
		_, _, err := store.Run(ctx, "c", "POST /x", "conflict", []byte("body-b"), ok)
		if !errors.Is(err, idempotency.ErrConflict) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("key is scoped by caller and by route", func(t *testing.T) {
		var calls atomic.Int32
		fn := func(pgx.Tx) (idempotency.Reply, error) { calls.Add(1); return replyOf(200, `{}`), nil }
		for _, scope := range [][2]string{{"c1", "POST /a"}, {"c2", "POST /a"}, {"c1", "POST /b"}} {
			if _, replayed, err := store.Run(ctx, scope[0], scope[1], "scoped", fp, fn); err != nil || replayed {
				t.Fatalf("%v: replayed=%v err=%v", scope, replayed, err)
			}
		}
		if calls.Load() != 3 {
			t.Fatalf("fn ran %d times, want 3", calls.Load())
		}
	})

	t.Run("a reply that is not 2xx is not stored", func(t *testing.T) {
		var calls atomic.Int32
		fn := func(pgx.Tx) (idempotency.Reply, error) { calls.Add(1); return replyOf(http.StatusNotFound, `{}`), nil }
		for range 2 {
			if got, replayed, err := store.Run(ctx, "c", "POST /x", "notfound", fp, fn); err != nil || replayed || got.Status != 404 {
				t.Fatalf("%+v replayed=%v err=%v", got, replayed, err)
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("fn ran %d times, want 2", calls.Load())
		}
	})

	t.Run("an error rolls back the change and the claim", func(t *testing.T) {
		boom := errors.New("boom")
		_, _, err := store.Run(ctx, "c", "POST /x", "rollback", fp, func(tx pgx.Tx) (idempotency.Reply, error) {
			if _, err := tx.Exec(ctx, `create table leaked (id int)`); err != nil {
				t.Fatal(err)
			}
			return idempotency.Reply{}, boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("got %v", err)
		}
		var exists bool
		if err := pool.QueryRow(ctx, `select to_regclass('leaked') is not null`).Scan(&exists); err != nil || exists {
			t.Fatalf("change survived the rollback: exists=%v err=%v", exists, err)
		}
		got, replayed, err := store.Run(ctx, "c", "POST /x", "rollback", fp, func(pgx.Tx) (idempotency.Reply, error) {
			return replyOf(200, `{"retried":true}`), nil
		})
		if err != nil || replayed || string(got.Body) != `{"retried":true}` {
			t.Fatalf("retry after error: %+v replayed=%v err=%v", got, replayed, err)
		}
	})

	t.Run("twenty concurrent duplicates run once", func(t *testing.T) {
		assertRunsOnce(t, store, "concurrent")
	})

	t.Run("twenty concurrent duplicates on a two-connection pool run once and do not deadlock", func(t *testing.T) {
		cfg := pool.Config().Copy()
		cfg.MaxConns = 2
		small, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(small.Close)
		assertRunsOnce(t, idempotency.New(small), "small-pool")
	})
}

func assertRunsOnce(t *testing.T, store *idempotency.Store, key string) {
	t.Helper()
	const n = 20
	var calls atomic.Int32
	var replays atomic.Int32
	bodies := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, replayed, err := store.Run(ctx, "c", "POST /x", key, fp, func(pgx.Tx) (idempotency.Reply, error) {
				calls.Add(1)
				time.Sleep(100 * time.Millisecond) // hold the claim so the others really wait on it
				return replyOf(http.StatusCreated, fmt.Sprintf(`{"call":%d}`, calls.Load())), nil
			})
			if replayed {
				replays.Add(1)
			}
			bodies[i], errs[i] = string(got.Body), err
		}()
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || bodies[i] != bodies[0] {
			t.Fatalf("request %d: body %q err %v (first body %q)", i, bodies[i], errs[i], bodies[0])
		}
	}
	if calls.Load() != 1 || replays.Load() != n-1 {
		t.Fatalf("fn ran %d times with %d replays, want 1 and %d", calls.Load(), replays.Load(), n-1)
	}
}
