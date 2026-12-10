-- +goose Up
-- A shipped card order ends `settled` once the acquirer's payout that lists its capture is confirmed (ADR 0051). The order
-- keeps the business date its capture was queued on (the poll's range) and the payout's date, amount and transfer.
-- payout_minor is the whole day's payout, not this order's share.
alter table orders
  drop constraint orders_status_check,
  add constraint orders_status_check check (
    status in ('paid', 'shipped', 'settled', 'delivered', 'refunding', 'refunded', 'canceled', 'capture_failed', 'refund_failed')),
  add column capture_business_date date,
  add column payout_date date,
  add column payout_minor bigint check (payout_minor > 0),
  add column payout_tx text check (payout_tx ~ '^0x[0-9a-f]{64}$'),
  add constraint orders_settled_has_payout check (status <> 'settled' or (payout_date is not null and payout_minor is not null and payout_tx is not null));

create index orders_shipped on orders (capture_business_date) where status = 'shipped';

-- +goose Down
update orders set status = 'shipped' where status = 'settled';
drop index orders_shipped;
alter table orders
  drop constraint orders_settled_has_payout,
  drop column payout_tx,
  drop column payout_minor,
  drop column payout_date,
  drop column capture_business_date,
  drop constraint orders_status_check,
  add constraint orders_status_check check (
    status in ('paid', 'shipped', 'delivered', 'refunding', 'refunded', 'canceled', 'capture_failed', 'refund_failed'));
