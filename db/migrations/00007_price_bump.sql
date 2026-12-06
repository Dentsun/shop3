-- +goose Up
-- The price_bump test hazard raises a session's total once, at its first read. price_bumped is the marker that
-- makes "once" hold under concurrent reads, and it stays set when the session is updated (ADR 0031).
alter table checkout_sessions add column price_bumped boolean not null default false;

-- +goose Down
alter table checkout_sessions drop column price_bumped;
