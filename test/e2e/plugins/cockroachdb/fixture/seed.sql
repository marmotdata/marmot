-- Fixture for the cockroachdb plugin test, run as root. Every object here appears in expected.json; change both together.
-- Automatic statistics would change row estimates at a time the test does not control; the explicit ANALYZE at the end sets them instead.
SET CLUSTER SETTING sql.stats.automatic_collection.enabled = false;

CREATE DATABASE shop;
USE shop;
COMMENT ON DATABASE shop IS 'E2E fixture shop';

CREATE SCHEMA inventory;

CREATE TABLE inventory.products (
    id INT8 PRIMARY KEY,
    sku STRING NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL
);
COMMENT ON TABLE inventory.products IS 'Things we sell';

-- No primary key: CockroachDB adds a hidden rowid column, which the catalog must not show.
CREATE TABLE inventory.stock_levels (
    product_id INT8 NOT NULL REFERENCES inventory.products (id),
    warehouse STRING NOT NULL,
    quantity INT8 NOT NULL DEFAULT 0
);

CREATE TABLE public.customers (
    id INT8 PRIMARY KEY,
    email STRING NOT NULL,
    name STRING,
    email_domain STRING AS (split_part(email, '@', 2)) STORED
);
COMMENT ON TABLE public.customers IS 'People who place orders';
COMMENT ON COLUMN public.customers.email IS 'Login email';

CREATE TABLE public.orders (
    id INT8 PRIMARY KEY,
    customer_id INT8 NOT NULL REFERENCES public.customers (id),
    status STRING NOT NULL DEFAULT 'new'
);

-- The product_id foreign key crosses schemas on purpose.
CREATE TABLE public.order_items (
    order_id INT8 NOT NULL REFERENCES public.orders (id),
    product_id INT8 NOT NULL REFERENCES inventory.products (id),
    quantity INT8 NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL,
    PRIMARY KEY (order_id, product_id)
);

-- A key to its own table over two columns: in the metadata, and no edge.
CREATE TABLE public.shifts (
    slot INT8 NOT NULL,
    site INT8 NOT NULL,
    previous_slot INT8,
    PRIMARY KEY (site, slot),
    CONSTRAINT shifts_previous FOREIGN KEY (site, previous_slot) REFERENCES public.shifts (site, slot)
);

CREATE VIEW public.order_totals AS
SELECT o.id AS order_id, o.customer_id, sum(i.quantity * i.unit_price) AS total
FROM public.orders o
JOIN public.order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;

CREATE MATERIALIZED VIEW public.customer_emails AS
SELECT id AS customer_id, email FROM public.customers;

INSERT INTO inventory.products VALUES (1, 'SKU-1', 9.99), (2, 'SKU-2', 19.50), (3, 'SKU-3', 4.25);
INSERT INTO inventory.stock_levels VALUES (1, 'north', 10), (2, 'north', 5);
INSERT INTO public.customers (id, email, name) VALUES (1, 'ada@example.com', 'Ada'), (2, 'bo@example.com', NULL);
INSERT INTO public.orders (id, customer_id) VALUES (1, 1), (2, 1), (3, 2);
INSERT INTO public.order_items VALUES (1, 1, 2, 9.99), (1, 2, 1, 19.50), (2, 3, 4, 4.25), (3, 1, 1, 9.99);
INSERT INTO public.shifts VALUES (1, 1, NULL);
REFRESH MATERIALIZED VIEW public.customer_emails;

-- Row estimates come from table statistics; collecting them now makes the counts exact. A materialized view cannot be analysed, so its estimate stays 0. The statistics cache fills asynchronously, so the test waits for these counts before running the plugin.
ANALYZE inventory.products;
ANALYZE inventory.stock_levels;
ANALYZE public.customers;
ANALYZE public.orders;
ANALYZE public.order_items;
ANALYZE public.shifts;
