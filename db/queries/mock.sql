-- name: InsertMockToken :exec
insert into mock_tokens (token_hash, merchant_id, checkout_session_id, max_amount_minor, currency, response_code,
                         expires_at, idempotency_key)
values (@token_hash, @merchant_id, @checkout_session_id, @max_amount_minor, @currency, @response_code,
        @expires_at, @idempotency_key);

-- name: LockMockToken :one
select * from mock_tokens where token_hash = @token_hash for update;

-- name: SpendMockToken :exec
update mock_tokens set used_at = @now where token_hash = @token_hash;

-- Deletes expired tokens together with the stored reply that holds their plaintext.
-- name: SweepExpiredMockTokens :exec
with gone as (
  delete from mock_tokens where expires_at <= @now returning merchant_id, idempotency_key
)
delete from idempotency i using gone
where i.route = @route and i.key = gone.idempotency_key and i.caller = @caller_prefix::text || gone.merchant_id;

-- name: NextMockLifecycleSeq :one
select nextval('mock_lifecycle_seq')::bigint;

-- name: InsertMockAuthorization :exec
insert into mock_authorizations (lifecycle_id, merchant_id, amount_minor, response_code, status, approval_code, created_at)
values (@lifecycle_id, @merchant_id, @amount_minor, @response_code, @status, @approval_code, @now);

-- name: LockMockAuthorization :one
select * from mock_authorizations where lifecycle_id = @lifecycle_id and merchant_id = @merchant_id for update;

-- name: ReverseMockAuthorization :exec
update mock_authorizations set status = 'reversed' where lifecycle_id = @lifecycle_id;

-- name: AddMockCapture :exec
update mock_authorizations
set captured_minor = captured_minor + @amount_minor, captured_final = captured_final or @final
where lifecycle_id = @lifecycle_id;

-- name: AddMockRefund :exec
update mock_authorizations set refunded_minor = refunded_minor + @amount_minor where lifecycle_id = @lifecycle_id;
