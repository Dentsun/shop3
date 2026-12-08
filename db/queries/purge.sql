-- A checkout session is purgeable once it expired before @cutoff without completing, and nothing refers to it: no
-- order, and no payment attempt (payments.session_id has no foreign key, so the database would not stop the delete).

-- name: DetachPurgeablePageSessions :execrows
update page_sessions set checkout_session_id = null
where checkout_session_id in (
  select cs.id from checkout_sessions cs
  where cs.status <> 'completed' and cs.expires_at < @cutoff
    and not exists (select 1 from orders o where o.checkout_session_id = cs.id)
    and not exists (select 1 from payments p where p.session_id = cs.id)
);

-- name: PurgeCheckoutSessions :execrows
delete from checkout_sessions cs
where cs.status <> 'completed' and cs.expires_at < @cutoff
  and not exists (select 1 from orders o where o.checkout_session_id = cs.id)
  and not exists (select 1 from payments p where p.session_id = cs.id);

-- A page session with no bag and no change since @cutoff. The cookie stays valid: the next add makes the row again.
-- name: PurgeEmptyPageSessions :execrows
delete from page_sessions where checkout_session_id is null and updated_at < @cutoff;

-- name: PurgeIdempotencyRows :execrows
delete from idempotency where created_at < @cutoff;

-- An authorization an order points at stays, so a later refund finds it.
-- name: PurgeMockAuthorizations :execrows
delete from mock_authorizations m
where m.created_at < @cutoff
  and not exists (select 1 from orders o where o.lifecycle_id = m.lifecycle_id);
