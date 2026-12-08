-- +goose Up
-- A settled x402 payment whose mint keeps failing ends mint_failed after a capped number of counted attempts
-- (ADR 0047): the money moved, so it is never failed, and the stuck mint is for a person.
alter table payments
  add column mint_attempts integer not null default 0,
  drop constraint payments_status_check,
  drop constraint payments_rail_columns,
  add constraint payments_status_check check (
    status in ('pending', 'approved', 'declined', 'rejected', 'reversed', 'settled', 'delivered', 'failed', 'mint_failed')),
  -- Not validated, as in 00006: the interim failed rows have no bounds.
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
      and status in ('pending', 'settled', 'delivered', 'failed', 'mint_failed'))
  ) not valid;

-- +goose Down
-- A mint_failed payment had settled, so it goes back to settled, where the reconciler tries its mint again.
update payments set status = 'settled', updated_at = now() where status = 'mint_failed';
alter table payments
  drop constraint payments_rail_columns,
  drop constraint payments_status_check,
  drop column mint_attempts,
  add constraint payments_status_check check (
    status in ('pending', 'approved', 'declined', 'rejected', 'reversed', 'settled', 'delivered', 'failed')),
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
  ) not valid;
