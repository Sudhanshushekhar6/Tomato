-- Transport outages never count toward the deterministic failure limit.
ALTER TABLE outbox
 ADD COLUMN publish_failures integer NOT NULL DEFAULT 0 CHECK (publish_failures >= 0),
 ADD COLUMN payload_failures integer NOT NULL DEFAULT 0 CHECK (payload_failures BETWEEN 0 AND 5);

CREATE TABLE dispatch_quarantine (
 stream_id text PRIMARY KEY,
 reason text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
