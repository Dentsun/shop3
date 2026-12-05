-- name: ClaimIdempotencyKey :execrows
insert into idempotency (caller, route, key, fingerprint, status, body)
values (@caller, @route, @key, @fingerprint, 0, '')
on conflict (caller, route, key) do nothing;

-- name: GetIdempotencyReply :one
select fingerprint, status, body from idempotency
where caller = @caller and route = @route and key = @key;

-- name: StoreIdempotencyReply :exec
update idempotency set status = @status, body = @body
where caller = @caller and route = @route and key = @key;
