//go:build integration

package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Dentsun/shop3/db/migrations"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func TestUp_Integration_SecondRunIsANoOp(t *testing.T) {
	pool := dbtest.New(t)
	if err := migrations.Up(context.Background(), pool); err != nil {
		t.Fatalf("second Up: %v", err)
	}
}

func TestProductsTable_Integration_RejectsBadRows(t *testing.T) {
	pool := dbtest.New(t)
	const insert = `insert into products (id, kind, name, description, category, price_minor, price_base)
		values ($1, $2, 'n', 'd', 'c', $3, $4)`
	one := int64(1)
	zero := int64(0)
	cases := []struct {
		name        string
		id, kind    string
		minor, base *int64
	}{
		{"both prices", "p1", "goods", &one, &one},
		{"no price", "p1", "goods", nil, nil},
		{"goods with only price_base", "p1", "goods", nil, &one},
		{"nft with only price_minor", "p1", "nft", &one, nil},
		{"price zero", "p1", "goods", &zero, nil},
		{"kind service", "p1", "service", &one, nil},
		{"id Bad_ID", "Bad_ID", "goods", &one, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(context.Background(), insert, tc.id, tc.kind, tc.minor, tc.base)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Fatalf("want SQLSTATE 23514, got %v", err)
			}
		})
	}
}
