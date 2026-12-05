-- name: GetPaymentByKey :one
select * from payments where idempotency_key = @idempotency_key;

-- name: GetPayment :one
select * from payments where id = @id;

-- Runs on the pool, not the claim transaction, so the intent commits before the acquirer is called.
-- name: InsertPendingPayment :execrows
insert into payments (id, session_id, rail, idempotency_key, status, amount_minor, payment_token, created_at, updated_at)
values (@id, @session_id, 'card', @idempotency_key, 'pending', @amount_minor, @payment_token, @now, @now)
on conflict (idempotency_key) do nothing;

-- name: ResolvePayment :execrows
update payments
set status = @status, response_code = @response_code, order_id = @order_id, payment_token = null, updated_at = @now
where id = @id and status = 'pending';

-- name: ListPendingCardPayments :many
select id, session_id from payments where rail = 'card' and status = 'pending' order by created_at, id;
