-- +goose Up
-- An x402 payment has no checkout session and is priced in USDC base units, so the card columns become optional and a
-- check ties each rail to its own columns. A signed payment is one (payer, nonce): the unique constraint is the
-- single point where it is accepted. Payer and nonce are stored lower-case.
alter table payments
  alter column session_id drop not null,
  alter column amount_minor drop not null,
  add column amount_base bigint,
  add column payer       text,
  add column nonce       text,
  add column product_id  text,
  add column deliver_to  text,
  add constraint payments_rail_columns check (
    (rail = 'card' and session_id is not null and amount_minor is not null
      and amount_base is null and payer is null and nonce is null and product_id is null and deliver_to is null)
    or
    (rail = 'x402' and session_id is null and amount_minor is null and payment_token is null
      and amount_base > 0 and payer ~ '^0x[0-9a-f]{40}$' and nonce ~ '^0x[0-9a-f]{64}$'
      and product_id is not null and deliver_to ~ '^0x[0-9a-f]{40}$')
  ),
  add constraint payments_payer_nonce unique (payer, nonce);

-- +goose Down
delete from payments where rail = 'x402';
alter table payments
  drop constraint payments_payer_nonce,
  drop constraint payments_rail_columns,
  drop column deliver_to,
  drop column product_id,
  drop column nonce,
  drop column payer,
  drop column amount_base,
  alter column amount_minor set not null,
  alter column session_id set not null;
