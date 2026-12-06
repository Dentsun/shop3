-- +goose Up
-- An order copies the session's lines and total when the card is approved, and never reads the catalog again.
create table orders (
  id                  text primary key check (id ~ '^ord_[0-9a-f]{32}$'),
  kind                text not null check (kind in ('goods', 'nft')),
  checkout_session_id text not null unique,
  items               jsonb not null,
  total_minor         bigint not null check (total_minor >= 0),
  status              text not null check (status in ('paid', 'shipped', 'delivered', 'refunding', 'refunded', 'canceled')),
  lifecycle_id        text,
  approval_code       text,
  capture_id          text,
  shipped_at          timestamptz,
  created_at          timestamptz not null,
  updated_at          timestamptz not null
);

-- One row per card authorization attempt, written before the acquirer is called (intent before effect).
create table payments (
  id              text primary key check (id ~ '^pay_[0-9a-f]{32}$'),
  order_id        text references orders (id),
  -- Deliberately no foreign key to checkout_sessions: the intent row is written on a second connection while the
  -- first holds the session row `for update`, and a foreign key would make that insert wait for its own lock.
  session_id      text not null,
  rail            text not null check (rail in ('card', 'x402')),
  idempotency_key text not null unique,
  status          text not null check (status in ('pending', 'approved', 'declined', 'rejected', 'reversed')),
  response_code   text,
  amount_minor    bigint not null check (amount_minor >= 0),
  -- Held only while the outcome is unknown: the acquirer fingerprints the whole request, so a repeat must send
  -- the same token. Cleared the moment the payment is resolved.
  payment_token   text,
  created_at      timestamptz not null,
  updated_at      timestamptz not null,
  check (status = 'pending' or payment_token is null)
);

create index payments_pending on payments (created_at) where status = 'pending';
create index orders_paid on orders (created_at) where status = 'paid';

-- +goose Down
drop table payments;
drop table orders;
