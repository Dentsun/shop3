-- name: UpsertProduct :exec
insert into products (id, kind, name, description, category, image, price_minor, price_base, sizes, active)
values (@id, @kind, @name, @description, @category, @image, @price_minor, @price_base, @sizes::text[], true)
on conflict (id) do update
set kind = excluded.kind, name = excluded.name, description = excluded.description,
    category = excluded.category, image = excluded.image,
    price_minor = excluded.price_minor, price_base = excluded.price_base, sizes = excluded.sizes, active = true
where (products.kind, products.name, products.description, products.category, products.image,
       products.price_minor, products.price_base, products.sizes, products.active)
      is distinct from
      (excluded.kind, excluded.name, excluded.description, excluded.category, excluded.image,
       excluded.price_minor, excluded.price_base, excluded.sizes, true);

-- name: DeactivateProductsNotIn :exec
update products set active = false where active and id <> all(@ids::text[]);

-- name: SearchProducts :many
select * from products
where active
  and (sqlc.narg('kind')::text is null or kind = sqlc.narg('kind'))
  and (sqlc.narg('max_price_minor')::bigint is null or price_minor <= sqlc.narg('max_price_minor'))
  and (sqlc.narg('max_price_base')::bigint is null or price_base <= sqlc.narg('max_price_base'))
  and not exists (
    select 1 from unnest(@terms::text[]) as term
    where strpos(lower(name || ' ' || description || ' ' || category), lower(term)) = 0)
order by kind, name, id;

-- name: GetActiveProduct :one
select * from products where id = @id and active;
