-- Fixture for the postgresql plugin test. Every object here appears in expected.json; change both together.
COMMENT ON DATABASE pgshop IS 'E2E fixture shop';

CREATE SCHEMA inventory;
CREATE SCHEMA sales;

CREATE TABLE inventory.products (
    id integer PRIMARY KEY,
    sku text NOT NULL,
    unit_price numeric(10,2) NOT NULL
);
COMMENT ON TABLE inventory.products IS 'Things we sell';

CREATE TABLE inventory.stock_levels (
    product_id integer NOT NULL REFERENCES inventory.products (id),
    warehouse text NOT NULL,
    quantity integer NOT NULL DEFAULT 0
);

CREATE TABLE sales.customers (
    id integer PRIMARY KEY,
    email text NOT NULL,
    name text
);
COMMENT ON TABLE sales.customers IS 'People who place orders';
COMMENT ON COLUMN sales.customers.email IS 'Login email';

CREATE TABLE sales.orders (
    id integer PRIMARY KEY,
    customer_id integer NOT NULL REFERENCES sales.customers (id),
    placed_at timestamp with time zone NOT NULL DEFAULT now(),
    status text NOT NULL DEFAULT 'new'
);

-- The product_id foreign key crosses schemas on purpose.
CREATE TABLE sales.order_items (
    order_id integer NOT NULL REFERENCES sales.orders (id),
    product_id integer NOT NULL REFERENCES inventory.products (id),
    quantity integer NOT NULL,
    unit_price numeric(10,2) NOT NULL
);

CREATE VIEW sales.order_totals AS
SELECT o.id AS order_id, o.customer_id, sum(i.quantity * i.unit_price) AS total
FROM sales.orders o
JOIN sales.order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;

INSERT INTO inventory.products VALUES (1, 'SKU-1', 9.99), (2, 'SKU-2', 19.50), (3, 'SKU-3', 4.25);
INSERT INTO inventory.stock_levels VALUES (1, 'north', 10), (2, 'north', 5);
INSERT INTO sales.customers VALUES (1, 'ada@example.com', 'Ada'), (2, 'bo@example.com', NULL);
INSERT INTO sales.orders (id, customer_id) VALUES (1, 1), (2, 1), (3, 2);
INSERT INTO sales.order_items VALUES (1, 1, 2, 9.99), (1, 2, 1, 19.50), (2, 3, 4, 4.25), (3, 1, 1, 9.99);

-- Two tables in one schema whose foreign keys share a constraint name, which PostgreSQL allows.
CREATE TABLE sales.returns (
    id integer PRIMARY KEY,
    order_id integer CONSTRAINT fk_dup REFERENCES sales.orders (id),
    -- A second foreign key between the same two tables still makes one edge.
    replacement_order_id integer REFERENCES sales.orders (id)
);
CREATE TABLE sales.refunds (
    id integer PRIMARY KEY,
    product_id integer CONSTRAINT fk_dup REFERENCES inventory.products (id)
);

-- A composite foreign key.
CREATE TABLE inventory.bins (
    warehouse text,
    code text,
    PRIMARY KEY (warehouse, code)
);
CREATE TABLE inventory.bin_moves (
    id integer PRIMARY KEY,
    warehouse text,
    code text,
    FOREIGN KEY (warehouse, code) REFERENCES inventory.bins (warehouse, code)
);

INSERT INTO sales.returns VALUES (1, 3, NULL);
INSERT INTO sales.refunds VALUES (1, 2);
INSERT INTO inventory.bins VALUES ('north', 'A1'), ('north', 'A2');
INSERT INTO inventory.bin_moves VALUES (1, 'north', 'A1');

-- A partitioned table with one partition: both are tables, and the first contains the second.
CREATE TABLE sales.visits (
    id integer,
    day date,
    PRIMARY KEY (id, day)
) PARTITION BY RANGE (day);
CREATE TABLE sales.visits_2026 PARTITION OF sales.visits FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
INSERT INTO sales.visits VALUES (1, '2026-03-01'), (2, '2026-04-01'), (3, '2026-04-01');

-- The pipeline signs in as a read-only role, as a catalog normally would.
CREATE ROLE catalog_reader LOGIN PASSWORD 'reader';
GRANT USAGE ON SCHEMA inventory, sales TO catalog_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA inventory, sales TO catalog_reader;

-- Row counts in the catalog come from pg_class.reltuples, which ANALYZE makes exact for tables this small.
ANALYZE;
