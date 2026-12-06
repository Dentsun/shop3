-- +goose Up
-- A capture or refund step the reconciler keeps failing ends in a terminal status. The failure count lives on the
-- order, so a restart keeps it (ADR 0030, ADR 0032).
alter table orders
  drop constraint orders_status_check,
  add constraint orders_status_check check (
    status in ('paid', 'shipped', 'delivered', 'refunding', 'refunded', 'canceled', 'capture_failed', 'refund_failed')),
  add column acquirer_failures integer not null default 0 check (acquirer_failures >= 0);

create index orders_refunding on orders (updated_at) where status = 'refunding';

-- +goose Down
update orders set status = 'paid' where status = 'capture_failed';
update orders set status = 'refunding' where status = 'refund_failed';
drop index orders_refunding;
alter table orders
  drop column acquirer_failures,
  drop constraint orders_status_check,
  add constraint orders_status_check check (status in ('paid', 'shipped', 'delivered', 'refunding', 'refunded', 'canceled'));
