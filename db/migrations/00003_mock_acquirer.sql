-- +goose Up
-- The built-in acquirer's own state (ADR 0014). It keeps no card number and no token: a token is stored as its
-- hash, and a card as the response code its test rule gives.
create table mock_tokens (
  token_hash          bytea primary key,
  merchant_id         text not null,
  checkout_session_id text not null,
  max_amount_minor    bigint not null check (max_amount_minor between 1 and 999999999999),
  currency            text not null check (currency ~ '^[A-Z]{3}$'),
  response_code       text not null check (response_code ~ '^[0-9]{2}$'),
  expires_at          timestamptz not null,
  idempotency_key     text not null,
  used_at             timestamptz
);

-- The last seven digits of a lifecycle ID. It wraps, and the date in front keeps IDs apart across days.
create sequence mock_lifecycle_seq maxvalue 9999999 cycle;

create table mock_authorizations (
  lifecycle_id   text primary key check (lifecycle_id ~ '^[0-9]{15}$'),
  merchant_id    text not null,
  amount_minor   bigint not null check (amount_minor between 1 and 999999999999),
  response_code  text not null check (response_code ~ '^[0-9]{2}$'),
  status         text not null check (status in ('approved', 'declined', 'timed_out', 'reversed')),
  approval_code  text,
  captured_minor bigint not null default 0 check (captured_minor >= 0),
  captured_final boolean not null default false,
  refunded_minor bigint not null default 0 check (refunded_minor >= 0),
  created_at     timestamptz not null
);

-- +goose Down
drop table mock_authorizations;
drop sequence mock_lifecycle_seq;
drop table mock_tokens;
