-- name: ClaimPageSession :one
-- Creates the row, or touches it, and either way holds its lock until the transaction ends, so two changes to one
-- bag run one after the other.
insert into page_sessions (id, created_at, updated_at)
values (@id, @now, @now)
on conflict (id) do update set updated_at = excluded.updated_at
returning checkout_session_id;

-- name: SetPageSessionCheckout :exec
update page_sessions set checkout_session_id = @checkout_session_id, updated_at = @now where id = @id;

-- name: GetPageSessionCheckout :one
select checkout_session_id from page_sessions where id = @id;
