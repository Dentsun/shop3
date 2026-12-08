//go:build integration

package purge

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func session(t *testing.T, pool *pgxpool.Pool, id, status string, expires time.Time) {
	t.Helper()
	exec(t, pool, `insert into checkout_sessions (id, status, currency, line_items, messages, total_minor, merchant_id, payment_provider, expires_at, created_at, updated_at)
		values ($1, $2, 'usd', '[]', '[]', 0, 'M', 'mock', $3, $3, $3)`, id, status, expires)
}

// cs and ps are IDs that match the tables' checks: a prefix and 32 hex digits.
func cs(n string) string { return "cs_" + n + "0000000000000000000000000000000" }
func ps(n string) string { return "ps_" + n + "0000000000000000000000000000000" }

func TestPurge_DeletesExpiredSessionsAndOldIdempotencyRows(t *testing.T) {
	pool := dbtest.New(t)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	svc := New(pool, clock.NewFake(now))
	old, fresh := now.Add(-25*time.Hour), now.Add(-time.Hour)

	session(t, pool, cs("1"), "not_ready_for_payment", old)                 // expired a day ago: goes
	session(t, pool, cs("2"), "ready_for_payment", fresh)                   // expired an hour ago, inside the grace: stays
	session(t, pool, cs("3"), "ready_for_payment", now.Add(10*time.Minute)) // live: stays
	session(t, pool, cs("4"), "completed", old)                             // an order points at it: stays
	session(t, pool, cs("5"), "canceled", old)                              // a payment attempt points at it: stays
	session(t, pool, cs("6"), "canceled", old)                              // old, canceled and unreferenced: goes
	exec(t, pool, `insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, created_at, updated_at)
		values ('ord_00000000000000000000000000000001', 'goods', $1, '[]', 1, 'paid', '202612070000001', $2, $2)`, cs("4"), old)
	exec(t, pool, `insert into payments (id, session_id, rail, idempotency_key, status, amount_minor, created_at, updated_at)
		values ('pay_00000000000000000000000000000001', $1, 'card', 'pk-1', 'declined', 1, $2, $2)`, cs("5"), old)

	// A page session on a doomed bag, one on a live bag, and one that holds nothing and has been idle a day.
	exec(t, pool, `insert into page_sessions (id, checkout_session_id, created_at, updated_at) values ($1, $2, $3, $3)`, ps("1"), cs("1"), now)
	exec(t, pool, `insert into page_sessions (id, checkout_session_id, created_at, updated_at) values ($1, $2, $3, $3)`, ps("2"), cs("3"), now)
	exec(t, pool, `insert into page_sessions (id, created_at, updated_at) values ($1, $2, $2)`, ps("3"), old)

	for key, at := range map[string]time.Time{"old-key": now.Add(-25 * time.Hour), "fresh-key": now.Add(-23 * time.Hour)} {
		exec(t, pool, `insert into idempotency (caller, route, key, fingerprint, status, body, created_at) values ('page', 'POST /bag', $1, '\x00', 200, '{}', $2)`, key, at)
	}
	for id, at := range map[string]time.Time{"202612070000001": old, "202612070000002": old, "202612070000003": fresh} {
		exec(t, pool, `insert into mock_authorizations (lifecycle_id, merchant_id, amount_minor, response_code, status, created_at) values ($1, 'M', 1, '00', 'approved', $2)`, id, at)
	}

	got, err := svc.Once(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Page session 1 loses its bag when session 1 goes, and then goes itself only once idle: it was touched now, so it stays.
	if got != (Result{Sessions: 2, PageSessions: 1, Keys: 1, Authorizations: 1}) {
		t.Fatalf("result %+v", got)
	}
	if n := count(t, pool, `select count(*) from checkout_sessions where id in ($1, $2, $3, $4)`, cs("2"), cs("3"), cs("4"), cs("5")); n != 4 {
		t.Fatalf("%d of the 4 sessions that must stay remain", n)
	}
	if count(t, pool, `select count(*) from checkout_sessions where id in ($1, $2)`, cs("1"), cs("6")) != 0 {
		t.Fatal("an expired, unreferenced session survived")
	}
	if count(t, pool, `select count(*) from page_sessions where id = $1 and checkout_session_id = $2`, ps("2"), cs("3")) != 1 {
		t.Fatal("the live bag's page session was touched")
	}
	if count(t, pool, `select count(*) from page_sessions where id = $1 and checkout_session_id is null`, ps("1")) != 1 ||
		count(t, pool, `select count(*) from page_sessions where id = $1`, ps("3")) != 0 {
		t.Fatal("the doomed bag's page session must be emptied and the idle empty one deleted")
	}
	if count(t, pool, `select count(*) from idempotency where key = 'fresh-key'`) != 1 || count(t, pool, `select count(*) from idempotency where key = 'old-key'`) != 0 {
		t.Fatal("idempotency rows: the fresh key must stay and the old one go")
	}
	if count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = '202612070000001'`) != 1 ||
		count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = '202612070000003'`) != 1 ||
		count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = '202612070000002'`) != 0 {
		t.Fatal("mock authorizations: the one an order uses and the fresh one stay, the old unused one goes")
	}

	again, err := New(pool, clock.NewFake(now.Add(48*time.Hour))).Once(context.Background())
	if err != nil || again.PageSessions != 2 {
		t.Fatalf("two days on: %+v %v, want both remaining page sessions gone", again, err)
	}
}
