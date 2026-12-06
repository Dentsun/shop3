-- name: InsertOrder :exec
insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, approval_code, created_at, updated_at)
values (@id, @kind, @checkout_session_id, @items, @total_minor, 'paid', @lifecycle_id, @approval_code, @now, @now);

-- name: GetOrder :one
select * from orders where id = @id;

-- name: LockOrder :one
select * from orders where id = @id for update;

-- name: MarkOrderShipped :exec
update orders set status = 'shipped', capture_id = @capture_id, shipped_at = @now, updated_at = @now where id = @id;

-- name: ListDueGoodsOrders :many
select id from orders where kind = 'goods' and status = 'paid' and created_at <= @due_before order by created_at, id;
