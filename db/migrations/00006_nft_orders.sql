-- +goose Up
-- An NFT order has no checkout session and is priced in USDC base units, so the goods columns become optional and a
-- check ties each kind to its own columns. No 0 is ever stored in a `_minor` column for an NFT.
alter table orders
  alter column checkout_session_id drop not null,
  alter column total_minor drop not null,
  add column total_base bigint,
  add column deliver_to text,
  add column token_id   bigint,
  add constraint orders_kind_columns check (
    (kind = 'goods' and checkout_session_id is not null and total_minor is not null
      and total_base is null and deliver_to is null and token_id is null)
    or
    (kind = 'nft' and checkout_session_id is null and total_minor is null
      and total_base is not null and total_base > 0 and deliver_to is not null and deliver_to ~ '^0x[0-9a-f]{40}$'
      and (token_id is null or (token_id > 0 and status = 'delivered')))
  );

-- An x402 payment moves pending, then settled (the USDC has moved), then delivered (the token is minted), or failed
-- (settlement was refused before any money moved). The signed authorization is a credential: it is kept only while
-- the payment is pending, because only the settle step needs it. Bounds are decimal text because validBefore may be
-- close to 2^256.
alter table payments
  drop constraint payments_status_check,
  drop constraint payments_rail_columns,
  add column valid_after  text,
  add column valid_before text,
  add column signature    text,
  add column settle_tx    text,
  add column mint_tx      text,
  add constraint payments_status_check check (
    status in ('pending', 'approved', 'declined', 'rejected', 'reversed', 'settled', 'delivered', 'failed'));

-- x402 rows from the interim step (ADR 0017) have no bounds and no stored signature, so they can never settle.
update payments set status = 'failed', response_code = 'interim_unsettled', updated_at = now()
where rail = 'x402' and status = 'pending';

alter table payments
  -- Not validated: the failed interim rows above have no bounds. Every new and changed row is checked.
  add constraint payments_rail_columns check (
    (rail = 'card' and session_id is not null and amount_minor is not null
      and amount_base is null and payer is null and nonce is null and product_id is null and deliver_to is null
      and valid_after is null and valid_before is null and signature is null and settle_tx is null and mint_tx is null
      and status in ('pending', 'approved', 'declined', 'rejected', 'reversed'))
    or
    (rail = 'x402' and session_id is null and amount_minor is null and payment_token is null
      and amount_base is not null and amount_base > 0
      and payer is not null and payer ~ '^0x[0-9a-f]{40}$' and nonce is not null and nonce ~ '^0x[0-9a-f]{64}$'
      and product_id is not null and deliver_to is not null and deliver_to ~ '^0x[0-9a-f]{40}$'
      and valid_after is not null and valid_after ~ '^[0-9]{1,78}$' and valid_before is not null and valid_before ~ '^[0-9]{1,78}$'
      and status in ('pending', 'settled', 'delivered', 'failed'))
  ) not valid,
  add constraint payments_signature_while_pending check (rail = 'card' or (status = 'pending') = (signature is not null));

create index payments_order on payments (order_id);
create index payments_x402_open on payments (created_at) where rail = 'x402' and status in ('pending', 'settled');

-- +goose Down
drop index payments_x402_open;
drop index payments_order;
delete from payments where rail = 'x402';
delete from orders where kind = 'nft';
alter table payments
  drop constraint payments_signature_while_pending,
  drop constraint payments_rail_columns,
  drop constraint payments_status_check,
  drop column mint_tx,
  drop column settle_tx,
  drop column signature,
  drop column valid_before,
  drop column valid_after,
  add constraint payments_status_check check (status in ('pending', 'approved', 'declined', 'rejected', 'reversed')),
  add constraint payments_rail_columns check (
    (rail = 'card' and session_id is not null and amount_minor is not null
      and amount_base is null and payer is null and nonce is null and product_id is null and deliver_to is null)
    or
    (rail = 'x402' and session_id is null and amount_minor is null and payment_token is null
      and amount_base > 0 and payer ~ '^0x[0-9a-f]{40}$' and nonce ~ '^0x[0-9a-f]{64}$'
      and product_id is not null and deliver_to ~ '^0x[0-9a-f]{40}$')
  );
alter table orders
  drop constraint orders_kind_columns,
  drop column token_id,
  drop column deliver_to,
  drop column total_base,
  alter column total_minor set not null,
  alter column checkout_session_id set not null;
