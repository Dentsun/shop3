package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/db"
)

// seedLockKey is the advisory lock that makes shops starting together seed one after the other.
const seedLockKey int64 = 0x73686f7033

// Store reads and seeds products in Postgres.
type Store struct{ pool *pgxpool.Pool }

// NewStore returns a Store on the pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Seed upserts every product by ID, rewriting only rows that differ, and deactivates the products not listed.
// It never deletes a row, and it is one transaction: a failure changes nothing.
func (s *Store) Seed(ctx context.Context, products []Product) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Without the lock, two shops upserting in different row orders could deadlock.
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, seedLockKey); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	q := db.New(tx)
	ids := make([]string, 0, len(products))
	for _, p := range products {
		ids = append(ids, p.ID)
		err := q.UpsertProduct(ctx, db.UpsertProductParams{
			ID: p.ID, Kind: p.Kind, Name: p.Name, Description: p.Description, Category: p.Category,
			Image: p.Image, PriceMinor: p.PriceMinor, PriceBase: p.PriceBase,
			Sizes: append([]string{}, p.Sizes...), // a nil slice would be NULL, and the column is not null
		})
		if err != nil {
			return fmt.Errorf("seed %s: %w", p.ID, err)
		}
	}
	if err := q.DeactivateProductsNotIn(ctx, ids); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	return nil
}

// Search lists active products matching the filter, goods before NFTs, then by name.
func (s *Store) Search(ctx context.Context, f Filter) ([]Product, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	params := db.SearchProductsParams{
		MaxPriceMinor: f.MaxPriceMinor,
		MaxPriceBase:  f.MaxPriceBase,
		Terms:         strings.Fields(f.Query),
	}
	if f.Kind != "" {
		params.Kind = &f.Kind
	}
	rows, err := db.New(s.pool).SearchProducts(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("search products: %w", err)
	}
	products := make([]Product, 0, len(rows))
	for _, r := range rows {
		products = append(products, fromRow(r))
	}
	return products, nil
}

// Get returns an active product, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Product, error) { return GetIn(ctx, s.pool, id) }

// GetIn is Get on a given connection, so a caller inside a transaction never takes a second pool connection.
func GetIn(ctx context.Context, q db.DBTX, id string) (Product, error) {
	row, err := db.New(q).GetActiveProduct(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Product{}, ErrNotFound
	}
	if err != nil {
		return Product{}, fmt.Errorf("get product: %w", err)
	}
	return fromRow(row), nil
}

func fromRow(r db.Product) Product {
	return Product{
		ID: r.ID, Kind: r.Kind, Name: r.Name, Description: r.Description, Category: r.Category,
		Image: r.Image, PriceMinor: r.PriceMinor, PriceBase: r.PriceBase, Sizes: r.Sizes,
	}
}
