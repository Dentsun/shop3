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
