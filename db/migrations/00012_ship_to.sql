-- +goose Up
-- The buyer and the fulfillment address a session was given (ADR 0050), copied to the order it pays for. Plain JSON
-- columns, null until set: an NFT order and a session not yet given an address have none.
alter table checkout_sessions add column buyer jsonb, add column ship_to jsonb;
alter table orders add column buyer jsonb, add column ship_to jsonb;

-- +goose Down
alter table orders drop column ship_to, drop column buyer;
alter table checkout_sessions drop column ship_to, drop column buyer;
