-- +goose Up
-- The sizes a goods product is sold in, in the order the page shows them. Empty for products with no size choice
-- and for every NFT. The seed writes the list from catalog.yaml; nothing reads a size out of a name.
alter table products
  add column sizes text[] not null default '{}',
  add constraint products_sizes_goods_only check (kind = 'goods' or cardinality(sizes) = 0),
  add constraint products_sizes_at_most_ten check (cardinality(sizes) <= 10);

-- +goose Down
alter table products
  drop constraint products_sizes_at_most_ten,
  drop constraint products_sizes_goods_only,
  drop column sizes;
