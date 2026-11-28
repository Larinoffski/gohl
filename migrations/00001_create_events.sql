-- +goose Up
CREATE TABLE events (
    tenant_id   text        NOT NULL,
    event_id    uuid        NOT NULL,
    subject_id  text,
    meter       text        NOT NULL,
    quantity    bigint      NOT NULL,
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, event_id),
    -- Cheap mirrors of the contract (api/openapi.yaml); the service validates first.
    CONSTRAINT events_tenant_id_length CHECK (char_length(tenant_id) BETWEEN 1 AND 128),
    CONSTRAINT events_subject_id_length CHECK (subject_id IS NULL OR char_length(subject_id) BETWEEN 1 AND 128),
    CONSTRAINT events_meter_length CHECK (char_length(meter) BETWEEN 1 AND 64),
    CONSTRAINT events_quantity_range CHECK (quantity BETWEEN 0 AND 9007199254740991)
);

-- +goose Down
DROP TABLE events;
