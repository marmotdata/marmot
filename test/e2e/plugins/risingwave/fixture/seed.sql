-- Seeds the dev database. Definitions are written the way RisingWave stores them (keywords upper case, aliases with AS), so the definition metadata in expected.json is this text. The Redpanda topics rw_events and rw_clicks_out exist before this runs.
CREATE SCHEMA shop;
CREATE TABLE shop.customers (id INT PRIMARY KEY, name VARCHAR, country VARCHAR);
COMMENT ON TABLE shop.customers IS 'Customers of the shop';
COMMENT ON COLUMN shop.customers.country IS 'ISO country code';
CREATE TABLE shop.orders (id INT PRIMARY KEY, customer_id INT, amount NUMERIC, placed_at TIMESTAMP);
INSERT INTO shop.customers VALUES (1, 'Ada', 'GB'), (2, 'Grace', 'US'), (3, 'Edsger', 'NL');
INSERT INTO shop.orders VALUES (1, 1, 10.5, '2026-01-01 10:00:00'), (2, 1, 4.5, '2026-01-02 10:00:00'), (3, 2, 7, '2026-01-03 10:00:00');
FLUSH;

CREATE SOURCE shop.clicks (user_id INT, page VARCHAR, ts TIMESTAMP) WITH (connector = 'datagen', fields.user_id.kind = 'sequence', fields.user_id.start = '1', fields.user_id.end = '100000', fields.page.length = '3', datagen.rows.per.second = '1') FORMAT PLAIN ENCODE JSON;
CREATE SOURCE shop.events (id INT, kind VARCHAR) WITH (connector = 'kafka', topic = 'rw_events', properties.bootstrap.server = 'redpanda:9092', scan.startup.mode = 'earliest') FORMAT PLAIN ENCODE JSON;
CREATE TABLE shop.events_table (id INT, kind VARCHAR) WITH (connector = 'kafka', topic = 'rw_events', properties.bootstrap.server = 'redpanda:9092') FORMAT PLAIN ENCODE JSON;

CREATE MATERIALIZED VIEW shop.order_totals AS SELECT customer_id, SUM(amount) AS total, COUNT(*) AS orders FROM shop.orders GROUP BY customer_id;
CREATE MATERIALIZED VIEW shop.big_spenders AS SELECT customer_id, total FROM shop.order_totals WHERE total > 10;
CREATE MATERIALIZED VIEW shop.page_views AS SELECT page, COUNT(*) AS views FROM shop.clicks GROUP BY page;
CREATE MATERIALIZED VIEW shop.event_kinds AS SELECT kind, COUNT(*) AS n FROM shop.events GROUP BY kind;
CREATE VIEW shop.customer_names AS SELECT id, name FROM shop.customers;
CREATE INDEX idx_orders_customer ON shop.orders(customer_id);
CREATE FUNCTION shop.add_tax(a NUMERIC) RETURNS NUMERIC LANGUAGE sql AS 'SELECT a * 1.2';

CREATE SINK shop.order_totals_blackhole FROM shop.order_totals WITH (connector = 'blackhole');
CREATE SINK shop.order_totals_pg FROM shop.order_totals WITH (connector = 'postgres', host = 'postgres', port = '5432', user = 'warehouse', password = 'warehouse', database = 'warehouse', schema = 'marts', table = 'order_totals', type = 'upsert', primary_key = 'customer_id');
CREATE SINK shop.clicks_kafka AS SELECT user_id, page FROM shop.clicks WITH (connector = 'kafka', properties.bootstrap.server = 'redpanda:9092', topic = 'rw_clicks_out') FORMAT PLAIN ENCODE JSON (force_append_only = 'true');
