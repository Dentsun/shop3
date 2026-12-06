-- name: InsertOrder :exec
insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, approval_code, created_at, updated_at)
values (@id, @kind, @checkout_session_id::text, @items, @total_minor::bigint, 'paid', @lifecycle_id, @approval_code, @now, @now);

-- name: InsertNFTOrder :exec
insert into orders (id, kind, items, total_base, status, deliver_to, created_at, updated_at)
values (@id, 'nft', @items, @total_base, 'paid', @deliver_to, @now, @now);

-- name: GetOrder :one
select * from orders where id = @id;

-- name: LockOrder :one
select * from orders where id = @id for update;

-- name: MarkOrderShipped :exec
update orders set status = 'shipped', capture_id = @capture_id, shipped_at = @now, updated_at = @now where id = @id;

-- name: ListDueGoodsOrders :many
select id from orders where kind = 'goods' and status = 'paid' and created_at <= @due_before order by created_at, id;

-- name: CancelNFTOrder :execrows
update orders set status = 'canceled', updated_at = @now where id = @id and kind = 'nft' and status = 'paid';

-- name: DeliverNFTOrder :execrows
update orders set status = 'delivered', token_id = @token_id, updated_at = @now where id = @id and kind = 'nft' and status = 'paid';
