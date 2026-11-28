-- +goose Up
-- quantity is numeric: arbitrary precision, so no sum of valid events can overflow (ADR 0031).
CREATE TABLE usage_hourly (
    tenant_id text        NOT NULL,
    meter     text        NOT NULL,
    bucket    timestamptz NOT NULL,
    quantity  numeric     NOT NULL,
    events    bigint      NOT NULL,
    PRIMARY KEY (tenant_id, meter, bucket),
    CONSTRAINT usage_hourly_quantity_non_negative CHECK (quantity >= 0),
    CONSTRAINT usage_hourly_events_positive CHECK (events >= 1)
);

-- +goose Down
DROP TABLE usage_hourly;
