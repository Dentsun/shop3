-- +goose Up
-- A visitor's page session (ADR 0037): the cookie carries the id, and the bag is the open checkout session it points
-- at. Nothing purges this table yet; a sweep is a follow-up.
create table page_sessions (
  id                  text primary key check (id ~ '^ps_[0-9a-f]{32}$'),
  checkout_session_id text references checkout_sessions (id),
  created_at          timestamptz not null,
  updated_at          timestamptz not null
);

-- +goose Down
drop table page_sessions;
