-- A proposed partner is durable across worker and configuration changes.
ALTER TABLE offers ADD COLUMN paired_order_id uuid REFERENCES orders(id)
    CHECK (paired_order_id <> order_id);
CREATE UNIQUE INDEX offers_pair_pending ON offers (paired_order_id)
    WHERE state='PENDING' AND paired_order_id IS NOT NULL;

CREATE TABLE routes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    rider_id uuid NOT NULL REFERENCES riders(actor_id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    closed_at timestamptz
);
CREATE UNIQUE INDEX routes_live_rider ON routes (rider_id) WHERE closed_at IS NULL;

CREATE TABLE route_stops (
    route_id uuid NOT NULL REFERENCES routes(id),
    position smallint NOT NULL CHECK (position IN (1,2)),
    order_id uuid NOT NULL REFERENCES orders(id),
    released_at timestamptz,
    PRIMARY KEY (route_id, position),
    UNIQUE (route_id, order_id)
);
-- One plan per order, even after release, bounds cumulative detour.
CREATE UNIQUE INDEX stops_order ON route_stops (order_id);
CREATE TRIGGER immutable_partner BEFORE UPDATE OF paired_order_id ON offers
    FOR EACH ROW EXECUTE FUNCTION protect_history();
