-- name: InsertCheckoutSession :exec
insert into checkout_sessions (id, status, currency, line_items, messages, total_minor, merchant_id,
                               payment_provider, expires_at, created_at, updated_at)
values (@id, @status, 'usd', @line_items, @messages, @total_minor, @merchant_id,
        @payment_provider, @expires_at, @now, @now);

-- name: GetCheckoutSession :one
select * from checkout_sessions where id = @id;

-- name: LockCheckoutSession :one
select * from checkout_sessions where id = @id for update;

-- name: ReplaceCheckoutSessionItems :exec
update checkout_sessions
set status = @status, line_items = @line_items, messages = @messages, total_minor = @total_minor,
    expires_at = @expires_at, version = version + 1, updated_at = @now
where id = @id;

-- name: SetCheckoutSessionShipTo :exec
-- Leaves the items and total alone: giving an address never re-prices the session.
update checkout_sessions
set status = @status, messages = @messages, buyer = coalesce(sqlc.narg('buyer'), buyer),
    ship_to = coalesce(sqlc.narg('ship_to'), ship_to), expires_at = @expires_at, version = version + 1, updated_at = @now
where id = @id;

-- name: CancelCheckoutSession :exec
update checkout_sessions
set status = 'canceled', version = version + 1, updated_at = @now
where id = @id;

-- name: CompleteCheckoutSession :exec
update checkout_sessions
set status = 'completed', order_id = @order_id, version = version + 1, updated_at = @now
where id = @id;

-- name: BumpPaymentAttempt :exec
update checkout_sessions
set payment_attempt = payment_attempt + 1, version = version + 1, updated_at = @now
where id = @id;

-- name: BumpCheckoutSessionTotal :exec
-- The test hazard price_bump. skip locked: a session a payment holds is left alone, so a read never queues behind
-- the acquirer call; it is bumped by a later read. Only an open session is bumped, so a completed one keeps its
-- order's total.
update checkout_sessions
set total_minor = checkout_sessions.total_minor + @amount, price_bumped = true,
    version = checkout_sessions.version + 1, updated_at = @now
where id = (
  select s.id from checkout_sessions s
  where s.id = @id and not s.price_bumped and s.status in ('not_ready_for_payment', 'ready_for_payment') and s.expires_at > @now
  for update skip locked
);
