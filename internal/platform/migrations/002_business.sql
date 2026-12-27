CREATE TABLE actors (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    role text NOT NULL CONSTRAINT actors_role CHECK (role IN ('customer','restaurant','rider','admin')),
    enabled boolean NOT NULL DEFAULT true,
    token_version integer NOT NULL DEFAULT 1 CONSTRAINT actors_version CHECK (token_version > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, role)
);

CREATE TABLE restaurants (
    actor_id uuid PRIMARY KEY,
    role text GENERATED ALWAYS AS ('restaurant') STORED,
    lat double precision NOT NULL CONSTRAINT restaurants_lat CHECK (lat BETWEEN -85.05112878 AND 85.05112878),
    lng double precision NOT NULL CONSTRAINT restaurants_lng CHECK (lng BETWEEN -180 AND 180),
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (actor_id, role) REFERENCES actors (id, role)
);

CREATE TABLE riders (
    actor_id uuid PRIMARY KEY,
    role text GENERATED ALWAYS AS ('rider') STORED,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (actor_id, role) REFERENCES actors (id, role)
);

CREATE TABLE rider_slots (
    rider_id uuid NOT NULL REFERENCES riders (actor_id),
    slot_no integer NOT NULL CONSTRAINT rider_slots_positive CHECK (slot_no > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (rider_id, slot_no)
);

-- Every rider must have at least one physical slot at commit.
ALTER TABLE riders ADD COLUMN first_slot integer GENERATED ALWAYS AS (1) STORED,
    ADD CONSTRAINT riders_min_capacity FOREIGN KEY (actor_id, first_slot)
    REFERENCES rider_slots (rider_id, slot_no) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE orders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id uuid NOT NULL,
    customer_role text GENERATED ALWAYS AS ('customer') STORED,
    restaurant_id uuid NOT NULL REFERENCES restaurants (actor_id),
    pickup_lat double precision NOT NULL CONSTRAINT orders_pickup_lat CHECK (pickup_lat BETWEEN -85.05112878 AND 85.05112878),
    pickup_lng double precision NOT NULL CONSTRAINT orders_pickup_lng CHECK (pickup_lng BETWEEN -180 AND 180),
    drop_lat double precision NOT NULL CONSTRAINT orders_drop_lat CHECK (drop_lat BETWEEN -85.05112878 AND 85.05112878),
    drop_lng double precision NOT NULL CONSTRAINT orders_drop_lng CHECK (drop_lng BETWEEN -180 AND 180),
    total bigint NOT NULL CONSTRAINT orders_total CHECK (total > 0),
    status text NOT NULL CONSTRAINT orders_status CHECK (status IN ('PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED','CANCELLED')),
    version bigint NOT NULL DEFAULT 1 CONSTRAINT orders_version CHECK (version >= 1),
    status_since timestamptz NOT NULL DEFAULT now(),
    dispatch_generation bigint NOT NULL DEFAULT 0 CONSTRAINT orders_generation CHECK (dispatch_generation >= 0),
    search_round integer NOT NULL DEFAULT 1 CONSTRAINT orders_round CHECK (search_round >= 1),
    empty_searches integer NOT NULL DEFAULT 0 CONSTRAINT orders_searches CHECK (empty_searches >= 0),
    cancel_reason text,
    delivered_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (customer_id, customer_role) REFERENCES actors (id, role),
    UNIQUE (customer_id, id),
    UNIQUE (id, total),
    CONSTRAINT orders_cancel CHECK ((status = 'CANCELLED') = (cancel_reason IS NOT NULL)
        AND (cancel_reason IS NULL OR (length(cancel_reason) <= 256 AND cancel_reason ~ '[^[:space:]]'))),
    CONSTRAINT orders_delivery CHECK ((status = 'DELIVERED') = (delivered_at IS NOT NULL))
);

CREATE TABLE create_keys (
    customer_id uuid NOT NULL,
    key text NOT NULL CONSTRAINT create_keys_valid CHECK (octet_length(key) <= 128 AND key ~ '[^[:space:]]'),
    fingerprint bytea NOT NULL,
    order_id uuid NOT NULL UNIQUE,
    response_json jsonb NOT NULL,
    response_status integer NOT NULL CONSTRAINT create_keys_status CHECK (response_status = 201),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (customer_id, key),
    CONSTRAINT create_keys_owner FOREIGN KEY (customer_id, order_id)
        REFERENCES orders (customer_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE payments (
    event_id text PRIMARY KEY CONSTRAINT payments_event CHECK (event_id ~ '[^[:space:]]'),
    order_id uuid NOT NULL UNIQUE,
    amount bigint NOT NULL,
    signed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    raw_digest bytea NOT NULL,
    review_required boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT payments_total FOREIGN KEY (order_id, amount) REFERENCES orders (id, total)
);

CREATE TABLE offers (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id uuid NOT NULL REFERENCES orders (id),
    rider_id uuid NOT NULL,
    slot_no integer NOT NULL,
    search_round integer NOT NULL CONSTRAINT offers_round CHECK (search_round >= 1),
    state text NOT NULL CONSTRAINT offers_state CHECK (state IN ('PENDING','EXPIRED','ASSIGNED','COMPLETED','CANCELLED')),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz,
    closed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (rider_id, slot_no) REFERENCES rider_slots (rider_id, slot_no),
    UNIQUE (order_id, search_round, rider_id),
    CONSTRAINT offers_deadline CHECK (isfinite(issued_at) AND expires_at = issued_at + interval '30 seconds'),
    CONSTRAINT offers_window CHECK (accepted_at >= issued_at AND accepted_at < expires_at),
    CONSTRAINT offers_acceptance CHECK (state = 'CANCELLED' OR
        (accepted_at IS NOT NULL) = (state IN ('ASSIGNED','COMPLETED'))),
    CONSTRAINT offers_closed CHECK ((closed_at IS NOT NULL) = (state IN ('EXPIRED','COMPLETED','CANCELLED'))
        AND (closed_at IS NULL OR closed_at >= coalesce(accepted_at, issued_at)))
);

CREATE TABLE order_events (
    order_id uuid NOT NULL REFERENCES orders (id),
    version bigint NOT NULL CONSTRAINT order_events_version CHECK (version >= 1),
    kind text NOT NULL,
    status text NOT NULL CONSTRAINT order_events_status CHECK (status IN ('PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED','CANCELLED')),
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor_id uuid REFERENCES actors (id),
    payload jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (order_id, version)
);

CREATE TABLE outbox (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id uuid NOT NULL REFERENCES orders (id),
    generation bigint NOT NULL CONSTRAINT outbox_generation CHECK (generation >= 0),
    kind text NOT NULL CONSTRAINT outbox_kind CHECK (kind = 'MATCH'),
    due_at timestamptz NOT NULL,
    next_publish_at timestamptz NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CONSTRAINT outbox_attempts CHECK (attempts >= 0),
    lease_token uuid,
    lease_until timestamptz,
    published_at timestamptz,
    consumed_at timestamptz,
    dead_at timestamptz,
    last_error_code text,
    trace_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (order_id, generation),
    CONSTRAINT outbox_terminal CHECK (dead_at IS NULL OR consumed_at IS NULL),
    CONSTRAINT outbox_lease CHECK ((lease_token IS NULL) = (lease_until IS NULL)),
    CONSTRAINT outbox_schedule CHECK (next_publish_at >= due_at)
);

CREATE UNIQUE INDEX offers_live_order ON offers (order_id) WHERE state IN ('PENDING','ASSIGNED');
CREATE UNIQUE INDEX offers_live_slot ON offers (rider_id, slot_no) WHERE state IN ('PENDING','ASSIGNED');
CREATE UNIQUE INDEX offers_accepted_order ON offers (order_id) WHERE accepted_at IS NOT NULL;
CREATE INDEX offers_due ON offers (expires_at, id) WHERE state = 'PENDING';
CREATE INDEX offers_poll ON offers (rider_id, expires_at) WHERE state = 'PENDING';
CREATE INDEX offers_history ON offers (order_id, issued_at DESC);
CREATE INDEX offers_slot ON offers (rider_id, slot_no);
CREATE INDEX orders_kitchen ON orders (restaurant_id, status, created_at);
CREATE INDEX orders_customer ON orders (customer_id, created_at DESC);
CREATE INDEX orders_ready ON orders (status_since, id) WHERE status = 'READY';
CREATE INDEX outbox_due ON outbox (next_publish_at, id) WHERE consumed_at IS NULL AND dead_at IS NULL;

-- History cannot be rewritten to free a previously accepted order.
CREATE FUNCTION protect_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'immutable business record' USING ERRCODE = '23514', CONSTRAINT = TG_NAME;
END
$$;
CREATE TRIGGER immutable_events BEFORE UPDATE OR DELETE ON order_events
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_keys BEFORE UPDATE OR DELETE ON create_keys
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_payments BEFORE DELETE OR UPDATE OF event_id, order_id, amount,
    signed_at, received_at, raw_digest, created_at ON payments
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_offers BEFORE DELETE OR UPDATE OF id, order_id, rider_id, slot_no,
    search_round, issued_at, expires_at, created_at ON offers
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_acceptance BEFORE UPDATE ON offers FOR EACH ROW
    WHEN (OLD.accepted_at IS NOT NULL AND NEW.accepted_at IS DISTINCT FROM OLD.accepted_at)
    EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_actors BEFORE UPDATE OF id, role ON actors
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_restaurants BEFORE UPDATE OF actor_id ON restaurants
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_riders BEFORE UPDATE OF actor_id ON riders
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_slots BEFORE UPDATE OR DELETE ON rider_slots
    FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_orders BEFORE UPDATE OF id, customer_id, restaurant_id, pickup_lat,
    pickup_lng, drop_lat, drop_lng, total ON orders FOR EACH ROW EXECUTE FUNCTION protect_history();
CREATE TRIGGER immutable_work BEFORE UPDATE OF id, order_id, generation ON outbox
    FOR EACH ROW EXECUTE FUNCTION protect_history();
