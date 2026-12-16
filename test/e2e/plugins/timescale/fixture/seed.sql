-- Fixture for the timescale plugin test. Every object here appears in expected.json; change both together. Timestamps are fixed so the chunk count never depends on when the test runs.
COMMENT ON DATABASE tsshop IS 'E2E fixture shop';

CREATE TABLE devices (
    id integer PRIMARY KEY,
    label text NOT NULL
);
COMMENT ON TABLE devices IS 'Sensors in the field';
COMMENT ON COLUMN devices.label IS 'Printed on the case';

CREATE TABLE customers (
    id integer PRIMARY KEY,
    email text NOT NULL,
    plan text DEFAULT 'free'
);

CREATE TABLE conditions (
    time timestamptz NOT NULL,
    device_id integer NOT NULL REFERENCES devices (id),
    temperature double precision
);
COMMENT ON TABLE conditions IS 'Sensor readings';

SELECT create_hypertable('conditions', 'time', chunk_time_interval => INTERVAL '1 day');

INSERT INTO devices VALUES (1, 'north'), (2, 'south');
INSERT INTO customers VALUES (1, 'ada@example.com', 'pro');
INSERT INTO conditions VALUES
    ('2026-01-01 00:00:00+00', 1, 20.5),
    ('2026-01-01 12:00:00+00', 2, 21.0),
    ('2026-01-02 06:00:00+00', 1, 19.5);

ALTER TABLE conditions SET (
    timescaledb.compress,
    timescaledb.compress_segmentby = 'device_id',
    timescaledb.compress_orderby = 'time DESC'
);

CREATE MATERIALIZED VIEW conditions_daily
WITH (timescaledb.continuous) AS
SELECT time_bucket('1 day', time) AS bucket, device_id, avg(temperature) AS avg_temp
FROM conditions
GROUP BY 1, 2;

CREATE VIEW device_labels AS
SELECT d.id AS device_id, d.label FROM devices d;

-- The pipeline signs in as a role that can only read, the way a catalog connects in production.
CREATE ROLE catalog_reader LOGIN PASSWORD 'reader';
GRANT SELECT ON ALL TABLES IN SCHEMA public TO catalog_reader;
