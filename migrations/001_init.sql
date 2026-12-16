-- Subscriptions: the aggregate's persistent state.
-- price_cents is BIGINT — money is integer minor units everywhere,
-- never floating point. version backs optimistic locking.
CREATE TABLE subscriptions (
    id          TEXT        PRIMARY KEY,
    customer_id TEXT        NOT NULL,
    plan_id     TEXT        NOT NULL,
    price_cents BIGINT      NOT NULL CHECK (price_cents > 0),
    status      TEXT        NOT NULL CHECK (status IN ('ACTIVE', 'CANCELLED')),
    start_date  TIMESTAMPTZ NOT NULL,
    version     BIGINT      NOT NULL DEFAULT 1
);

CREATE INDEX idx_subscriptions_customer ON subscriptions (customer_id);

-- Transactional outbox: domain events are inserted in the SAME
-- transaction as the state change that produced them, then delivered
-- asynchronously by a dispatcher. processed_at marks delivery.
CREATE TABLE outbox_events (
    id           BIGSERIAL   PRIMARY KEY,
    event_name   TEXT        NOT NULL,
    aggregate_id TEXT        NOT NULL,
    payload      JSONB       NOT NULL,
    occurred_at  TIMESTAMPTZ NOT NULL,
    processed_at TIMESTAMPTZ,
    attempts     INT         NOT NULL DEFAULT 0
);

-- The dispatcher polls unprocessed events in order.
CREATE INDEX idx_outbox_unprocessed ON outbox_events (id) WHERE processed_at IS NULL;
