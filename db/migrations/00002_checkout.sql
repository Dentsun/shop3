-- +goose Up
create table checkout_sessions (
  id              text primary key check (id ~ '^cs_[0-9a-f]{32}$'),
  status          text not null check (status in ('not_ready_for_payment', 'ready_for_payment', 'completed', 'canceled')),
  currency        text not null check (currency = 'usd'),
  -- Copied from the catalog when the session is made or updated, never read back from products.
  line_items      jsonb not null,
  messages        jsonb not null,
  total_minor     bigint not null check (total_minor >= 0),
  merchant_id     text not null,
  payment_provider text not null,
  payment_attempt integer not null default 1 check (payment_attempt >= 1),
  expires_at      timestamptz not null,
  order_id        text,
  version         integer not null default 1,
  created_at      timestamptz not null,
  updated_at      timestamptz not null
);

-- A reply is stored with the change it answers, in one transaction, so a committed row always has its reply.
create table idempotency (
  caller      text not null,
  route       text not null,
  key         text not null,
  fingerprint bytea not null,
  status      integer not null,
  body        bytea not null,
  created_at  timestamptz not null default now(),
  primary key (caller, route, key)
);

-- +goose Down
drop table idempotency;
drop table checkout_sessions;
