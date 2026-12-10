//go:build integration

package migrations_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Dentsun/shop3/db/migrations"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func TestUp_Integration_SecondRunIsANoOp(t *testing.T) {
	pool := dbtest.New(t)
	if err := migrations.Up(context.Background(), pool); err != nil {
		t.Fatalf("second Up: %v", err)
	}
}

func TestUp_Integration_ConcurrentStartsApplyEachMigrationOnce(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	if _, err := pool.Exec(ctx, `drop table page_sessions; drop table payments; drop table orders; drop table mock_authorizations; drop sequence mock_lifecycle_seq; drop table mock_tokens; drop table idempotency; drop table checkout_sessions; drop table products; drop table goose_db_version`); err != nil {
		t.Fatal(err)
	}
	const shops = 12
	// Each shop is its own process with its own pool, so each gets one here too.
	pools := make([]*pgxpool.Pool, shops)
	for i := range pools {
		p, err := pgxpool.New(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		pools[i] = p
	}
	start := make(chan struct{})
	errs := make(chan error, shops)
	var wg sync.WaitGroup
	for _, p := range pools {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- migrations.Up(ctx, p)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Up: %v", err)
		}
	}
	var v1, v2, v3, v4 int
	if err := pool.QueryRow(ctx, `select count(*) filter (where version_id = 1), count(*) filter (where version_id = 2), count(*) filter (where version_id = 3), count(*) filter (where version_id = 4)
		from goose_db_version where is_applied`).Scan(&v1, &v2, &v3, &v4); err != nil {
		t.Fatal(err)
	}
	if v1 != 1 || v2 != 1 || v3 != 1 || v4 != 1 {
		t.Fatalf("versions 1 to 4 applied %d, %d, %d and %d times, want once each", v1, v2, v3, v4)
	}
	for _, table := range []string{"products", "checkout_sessions", "idempotency", "mock_tokens", "mock_authorizations", "orders", "payments"} {
		if _, err := pool.Exec(ctx, `select 1 from `+table+` limit 1`); err != nil { //nolint:gosec // table names are test literals
			t.Fatalf("%s table: %v", table, err)
		}
	}
}

func TestProductsTable_Integration_RejectsBadRows(t *testing.T) {
	pool := dbtest.New(t)
	const insert = `insert into products (id, kind, name, description, category, price_minor, price_base)
		values ($1, $2, $5, 'd', 'c', $3, $4)`
	one := int64(1)
	zero := int64(0)
	cases := []struct {
		name        string
		id, kind    string
		minor, base *int64
		productName string
	}{
		{"both prices", "p1", "goods", &one, &one, "n"},
		{"no price", "p1", "goods", nil, nil, "n"},
		{"goods with only price_base", "p1", "goods", nil, &one, "n"},
		{"nft with only price_minor", "p1", "nft", &one, nil, "n"},
		{"price zero", "p1", "goods", &zero, nil, "n"},
		{"kind service", "p1", "service", &one, nil, "n"},
		{"id Bad_ID", "Bad_ID", "goods", &one, nil, "n"},
		{"empty name", "p1", "goods", &one, nil, ""},
		{"id too long", strings.Repeat("a", 65), "goods", &one, nil, "n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(context.Background(), insert, tc.id, tc.kind, tc.minor, tc.base, tc.productName)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Fatalf("want SQLSTATE 23514, got %v", err)
			}
		})
	}
}

// mint_failed is an x402 status only, and Down turns such a row back into settled so it can run with one present.
func TestMintFailed_Integration_WidenedChecksDownThenUpAgain(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	const wallet = "0x90f79bf6eb2c4f870365e785982e1f101e93b906"
	x402Row := `insert into payments (id, rail, idempotency_key, status, payer, nonce, product_id, deliver_to, amount_base, valid_after, valid_before, settle_tx, mint_attempts, created_at, updated_at)
		values ('pay_` + strings.Repeat("a", 32) + `', 'x402', 'k1', 'mint_failed', '` + wallet + `', '0x` + strings.Repeat("1", 64) + `', 'cat-02', '` + wallet + `', 1, '0', '1', '0xab', 10, now(), now())`
	if _, err := pool.Exec(ctx, x402Row); err != nil {
		t.Fatalf("a mint_failed x402 payment was refused: %v", err)
	}
	_, err := pool.Exec(ctx, `insert into payments (id, session_id, rail, idempotency_key, status, amount_minor, created_at, updated_at)
		values ('pay_`+strings.Repeat("b", 32)+`', 'cs_x', 'card', 'k2', 'mint_failed', 100, now(), now())`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("a mint_failed card payment: want SQLSTATE 23514, got %v", err)
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 10); err != nil {
		t.Fatalf("down to 10 with a mint_failed row: %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `select status from payments`).Scan(&status); err != nil || status != "settled" {
		t.Fatalf("after Down: status %q, err %v; want settled", status, err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var attempts int
	if err := pool.QueryRow(ctx, `select mint_attempts from payments`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("after Up: mint_attempts %d, err %v; want the default 0", attempts, err)
	}
}

func TestPageSessions_Integration_DownThenUpAgain(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 9); err != nil {
		t.Fatalf("down to 9: %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('page_sessions') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("page_sessions after Down: exists=%v err=%v", exists, err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
	// A row names an existing checkout session or none, and its id has the page-session shape.
	_, err = pool.Exec(ctx, `insert into page_sessions (id, checkout_session_id, created_at, updated_at) values ('ps_x', null, now(), now())`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("a malformed id: want SQLSTATE 23514, got %v", err)
	}
	_, err = pool.Exec(ctx, `insert into page_sessions (id, checkout_session_id, created_at, updated_at) values ('ps_`+strings.Repeat("0", 32)+`', 'cs_missing', now(), now())`)
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("an unknown checkout session: want SQLSTATE 23503, got %v", err)
	}
}

// A settled order carries its payout; Down turns a settled order back into a shipped one, and Up widens the check again.
func TestSettledOrders_Integration_NeedAPayoutAndSurviveDownThenUp(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	id := "ord_" + strings.Repeat("c", 32)
	const insert = `insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, created_at, updated_at)
		values ($1, 'goods', 'cs_1', '[]', 3500, $2, '202612050000042', now(), now())`
	if _, err := pool.Exec(ctx, insert, id, "settled"); err == nil {
		t.Fatal("a settled order without a payout was accepted")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("want SQLSTATE 23514, got %v", err)
		}
	}
	if _, err := pool.Exec(ctx, insert, id, "shipped"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update orders set status = 'settled', payout_date = '2026-12-05', payout_minor = 9770, payout_tx = '0x'||repeat('a', 64)`); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if _, err := pool.Exec(ctx, `update orders set payout_tx = 'not a hash'`); err == nil {
		t.Fatal("a malformed transfer hash was accepted")
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 12); err != nil {
		t.Fatalf("down to 12 with a settled order: %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `select status from orders`).Scan(&status); err != nil || status != "shipped" {
		t.Fatalf("after Down: status %q, err %v; want shipped", status, err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
