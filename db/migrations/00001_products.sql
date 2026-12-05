-- +goose Up
create table products (
  id          text primary key check (id ~ '^[a-z0-9]+(-[a-z0-9]+)*$' and length(id) <= 64),
  kind        text not null check (kind in ('goods', 'nft')),
  name        text not null check (name <> ''),
  description text not null,
  category    text not null,
  image       text not null default '',
  price_minor bigint check (price_minor > 0),
  price_base  bigint check (price_base > 0),
  active      boolean not null default true,
  constraint products_one_price check (
    (kind = 'goods' and price_minor is not null and price_base is null) or
    (kind = 'nft' and price_base is not null and price_minor is null))
);

-- +goose Down
drop table products;
