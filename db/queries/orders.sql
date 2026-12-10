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
update orders set status = 'shipped', capture_id = @capture_id, capture_business_date = to_date(sqlc.narg('capture_business_date')::text, 'YYYY-MM-DD'), shipped_at = @now, updated_at = @now where id = @id;

-- name: ListDueGoodsOrders :many
select id from orders where kind = 'goods' and status = 'paid' and created_at <= @due_before order by created_at, id;

-- name: MarkOrderRefunding :exec
update orders set status = 'refunding', acquirer_failures = 0, updated_at = @now
where id = @id and kind = 'goods' and status in ('paid', 'shipped', 'settled');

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
-- buyer's contact details; it shows only where the parcel goes and, once settled, the payout.
select id, kind, status, items, total_minor, total_base, ship_to, coalesce(payout_date::text, '')::text as payout_date, payout_minor, payout_tx from orders where id = @id;

-- name: ShippedPayoutRange :one
-- The business dates the poll for payouts must cover: those of the shipped goods orders. An order shipped before the
-- capture date was kept falls back to the day it shipped. Both are empty when no order waits.
select coalesce(to_char(min(d), 'YYYY-MM-DD'), '')::text as first_date, coalesce(to_char(max(d), 'YYYY-MM-DD'), '')::text as last_date
from (select coalesce(capture_business_date, (shipped_at at time zone 'UTC')::date) as d
      from orders where kind = 'goods' and status = 'shipped') shipped;

-- name: SettleOrders :execrows
-- The one place an order becomes settled: only a shipped goods order of this shop, once, whatever the poll repeats.
update orders set status = 'settled', payout_date = to_date(@payout_date::text, 'YYYY-MM-DD'), payout_minor = @payout_minor::bigint, payout_tx = @payout_tx::text, updated_at = @now
where kind = 'goods' and status = 'shipped' and lifecycle_id = any(@lifecycle_ids::text[]);
