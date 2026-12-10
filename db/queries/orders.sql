-- name: InsertOrder :exec
insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, approval_code, buyer, ship_to, created_at, updated_at)
values (@id, @kind, @checkout_session_id::text, @items, @total_minor::bigint, 'paid', @lifecycle_id, @approval_code, @buyer, @ship_to, @now, @now);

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

-- name: MarkOrderRefunding :exec
update orders set status = 'refunding', acquirer_failures = 0, updated_at = @now
where id = @id and kind = 'goods' and status in ('paid', 'shipped');

-- name: MarkOrderRefunded :execrows
update orders set status = 'refunded', capture_id = coalesce(sqlc.narg('capture_id')::text, capture_id), updated_at = @now
where id = @id and status = 'refunding';

-- name: ListRefundingOrders :many
select id from orders where kind = 'goods' and status = 'refunding' order by updated_at, id;

-- name: CountAcquirerFailure :one
-- The right-hand sides read the old values, so the failure that reaches the cap flips the status exactly once.
update orders set acquirer_failures = acquirer_failures + 1,
  status = case when acquirer_failures + 1 >= @max_failures::int then @terminal_status::text else status end,
  updated_at = @now
where id = @id and status = @expected_status::text
returning status;

-- name: CancelNFTOrder :execrows
update orders set status = 'canceled', updated_at = @now where id = @id and kind = 'nft' and status = 'paid';

-- name: DeliverNFTOrder :execrows
update orders set status = 'delivered', token_id = @token_id, updated_at = @now where id = @id and kind = 'nft' and status = 'paid';

-- name: ListRecentOrders :many
-- Explicit columns: the page that shows these rows must never be able to read deliver_to or the card fields.
select id, kind, status, total_minor, total_base, created_at from orders order by created_at desc, id desc limit @max_rows::int;

-- name: GetOrderForPage :one
-- Explicit columns, as above: the order page must never be able to read deliver_to, the session, the card fields or the
-- buyer's contact details; it shows only where the parcel goes.
select id, kind, status, items, total_minor, total_base, ship_to from orders where id = @id;
