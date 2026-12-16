-- Keyspaces, a user type, tables, an index and a materialized view the cassandra plugin test discovers. Run with cqlsh inside the container.
CREATE KEYSPACE shop WITH replication = {'class': 'SimpleStrategy', 'replication_factor': 1} AND durable_writes = true;
CREATE TYPE shop.address (street text, city text);
CREATE TABLE shop.orders (
  customer_id uuid,
  order_date date,
  order_id timeuuid,
  total decimal,
  status text,
  ship_to frozen<address>,
  PRIMARY KEY ((customer_id), order_date, order_id)
) WITH CLUSTERING ORDER BY (order_date DESC, order_id ASC)
  AND comment = 'Orders by customer'
  AND default_time_to_live = 86400
  AND gc_grace_seconds = 3600;
CREATE INDEX orders_status_idx ON shop.orders (status);
CREATE TABLE shop.page_views (page text PRIMARY KEY, views counter);
CREATE MATERIALIZED VIEW shop.orders_by_status AS
  SELECT status, customer_id, order_date, order_id FROM shop.orders
  WHERE status IS NOT NULL AND customer_id IS NOT NULL AND order_date IS NOT NULL AND order_id IS NOT NULL
  PRIMARY KEY ((status), customer_id, order_date, order_id)
  WITH comment = 'Orders by status';
CREATE KEYSPACE audit WITH replication = {'class': 'NetworkTopologyStrategy', 'datacenter1': 1} AND durable_writes = false;
CREATE TABLE audit.events (id uuid PRIMARY KEY, kind text);
