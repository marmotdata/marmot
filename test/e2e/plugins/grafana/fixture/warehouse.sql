-- The warehouse the Warehouse data source queries and the postgresql plugin catalogs.
CREATE SCHEMA sales;
CREATE TABLE sales.orders (
    id         integer PRIMARY KEY,
    total      numeric(10, 2) NOT NULL,
    created_at timestamptz NOT NULL
);
INSERT INTO sales.orders VALUES
    (1, 12.50, '2026-12-01 09:00:00+00'),
    (2, 30.00, '2026-12-01 10:30:00+00'),
    (3, 7.25,  '2026-12-02 14:15:00+00');
