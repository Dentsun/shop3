-- name: GetPaymentByKey :one
select * from payments where idempotency_key = @idempotency_key;

-- name: GetPayment :one
select * from payments where id = @id;

-- Runs on the pool, not the claim transaction, so the intent commits before the acquirer is called.
-- name: InsertPendingPayment :execrows
insert into payments (id, session_id, rail, idempotency_key, status, amount_minor, payment_token, created_at, updated_at)
values (@id, @session_id::text, 'card', @idempotency_key, 'pending', @amount_minor::bigint, @payment_token, @now, @now)
on conflict (idempotency_key) do nothing;

-- name: ResolvePayment :execrows
update payments
set status = @status, response_code = @response_code, order_id = @order_id, payment_token = null, updated_at = @now
where id = @id and status = 'pending';

-- name: ListPendingCardPayments :many
select id, session_id::text as session_id from payments where rail = 'card' and status = 'pending' order by created_at, id;

-- The unique (payer, nonce) and the unique key make a repeat of one signed payment insert nothing.
-- name: InsertX402Payment :execrows
insert into payments (id, rail, idempotency_key, status, payer, nonce, product_id, deliver_to, amount_base, valid_after, valid_before, signature, created_at, updated_at)
values (@id, 'x402', @idempotency_key, 'pending', @payer, @nonce, @product_id, @deliver_to, @amount_base, @valid_after, @valid_before, @signature, @now, @now)
on conflict do nothing;

-- name: SetPaymentOrder :exec
update payments set order_id = @order_id where id = @id;

-- name: GetX402PaymentByPayerNonce :one
select * from payments where payer = @payer and nonce = @nonce;

-- A failed payment moved no money, so it frees its slot under the daily mint limits (ADR 0045).
-- name: CountX402PaymentsSince :one
select count(*) filter (where payer = @payer::text)::bigint as by_payer, count(*)::bigint as total
from payments where rail = 'x402' and status <> 'failed' and created_at >= @since;

-- name: GetPaymentByOrder :one
select * from payments where order_id = @order_id::text;

-- name: ListOpenX402Payments :many
select id from payments where rail = 'x402' and status in ('pending', 'settled') order by created_at, id;

-- The signature is a credential kept only while pending, so settling clears it.
-- name: SettleX402Payment :execrows
update payments set status = 'settled', settle_tx = @settle_tx, signature = null, updated_at = @now
where id = @id and status = 'pending';

-- name: FailX402Payment :execrows
update payments set status = 'failed', response_code = @response_code, signature = null, updated_at = @now
where id = @id and status = 'pending';

-- Counts one failed mint; the attempt that reaches the cap ends the payment mint_failed. No row means it was no
-- longer settled.
-- name: CountFailedMint :one
update payments
set mint_attempts = mint_attempts + 1,
    status = case when mint_attempts + 1 >= @cap::integer then 'mint_failed' else status end,
    updated_at = @now
where id = @id and status = 'settled'
returning status, mint_attempts;

-- name: DeliverX402Payment :execrows
update payments set status = 'delivered', mint_tx = @mint_tx, updated_at = @now
where id = @id and status = 'settled';
