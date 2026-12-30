-- Fixture for the oracle plugin test, run by sqlplus as SYSTEM in FREEPDB1. Every object in SHOP and INVENTORY appears in expected.json; change both together.
WHENEVER SQLERROR EXIT FAILURE
SET FEEDBACK OFF
CREATE USER inventory IDENTIFIED BY inventory QUOTA UNLIMITED ON users;
-- The owner of a materialized view needs the privilege itself, even when SYSTEM creates it.
GRANT CREATE MATERIALIZED VIEW TO shop;
CREATE TABLE inventory.products (
    id NUMBER(10) PRIMARY KEY,
    sku VARCHAR2(32 CHAR) NOT NULL,
    unit_price NUMBER(10,2) NOT NULL
);
COMMENT ON TABLE inventory.products IS 'Things we sell';
GRANT REFERENCES ON inventory.products TO shop;
GRANT SELECT ON inventory.products TO shop;
INSERT INTO inventory.products VALUES (1, 'SKU-1', 9.99);
INSERT INTO inventory.products VALUES (2, 'SKU-2', 19.5);

CREATE TABLE shop.customers (
    id NUMBER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email VARCHAR2(255) NOT NULL,
    name NVARCHAR2(100),
    email_upper VARCHAR2(255) GENERATED ALWAYS AS (UPPER(email)) VIRTUAL
);
COMMENT ON TABLE shop.customers IS 'People who place orders';
COMMENT ON COLUMN shop.customers.email IS 'Login email';

CREATE TABLE shop.orders (
    id NUMBER(10) PRIMARY KEY,
    customer_id NUMBER NOT NULL CONSTRAINT orders_customer_fk REFERENCES shop.customers (id),
    status VARCHAR2(20) DEFAULT 'new' NOT NULL,
    placed_at TIMESTAMP(3) DEFAULT SYSTIMESTAMP NOT NULL
);

-- The product_id foreign key crosses schemas on purpose.
CREATE TABLE shop.order_items (
    order_id NUMBER(10) NOT NULL CONSTRAINT items_order_fk REFERENCES shop.orders (id),
    product_id NUMBER(10) NOT NULL CONSTRAINT items_product_fk REFERENCES inventory.products (id),
    quantity NUMBER(5) DEFAULT 1 NOT NULL,
    CONSTRAINT order_items_pk PRIMARY KEY (order_id, product_id)
);

-- A key to its own table over two columns: in the metadata, and no edge.
CREATE TABLE shop.shifts (
    slot NUMBER(5) NOT NULL,
    site NUMBER(5) NOT NULL,
    previous_slot NUMBER(5),
    CONSTRAINT shifts_pk PRIMARY KEY (site, slot),
    CONSTRAINT shifts_previous_fk FOREIGN KEY (site, previous_slot) REFERENCES shop.shifts (site, slot)
);

-- The views and routines are created by their owner: SYSTEM may not read SHOP's tables into a materialized view it builds for SHOP.
CONNECT shop/shop@//localhost/FREEPDB1
WHENEVER SQLERROR EXIT FAILURE

CREATE VIEW shop.order_totals AS
SELECT o.id AS order_id, o.customer_id, SUM(i.quantity) AS items
FROM shop.orders o
JOIN shop.order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;

CREATE MATERIALIZED VIEW shop.customer_order_counts
BUILD IMMEDIATE REFRESH COMPLETE ON DEMAND AS
SELECT customer_id, COUNT(*) AS orders FROM shop.orders GROUP BY customer_id;

CREATE OR REPLACE PROCEDURE shop.close_order (p_id IN NUMBER) AS
BEGIN
    UPDATE shop.orders SET status = 'closed' WHERE id = p_id;
END;
/
CREATE OR REPLACE FUNCTION shop.order_count (p_customer IN NUMBER) RETURN NUMBER AS
    n NUMBER;
BEGIN
    SELECT COUNT(*) INTO n FROM shop.orders WHERE customer_id = p_customer;
    RETURN n;
END;
/

INSERT INTO shop.customers (email, name) VALUES ('ada@example.com', 'Ada');
INSERT INTO shop.customers (email, name) VALUES ('bo@example.com', NULL);
INSERT INTO shop.orders (id, customer_id) VALUES (1, 1);
INSERT INTO shop.orders (id, customer_id) VALUES (2, 1);
INSERT INTO shop.orders (id, customer_id) VALUES (3, 2);
INSERT INTO shop.order_items VALUES (1, 1, 2);
INSERT INTO shop.order_items VALUES (2, 2, 1);
INSERT INTO shop.shifts VALUES (1, 1, NULL);
COMMIT;
EXEC DBMS_MVIEW.REFRESH('SHOP.CUSTOMER_ORDER_COUNTS', 'C');
CONNECT system/E2eFixturePass1@//localhost/FREEPDB1
WHENEVER SQLERROR EXIT FAILURE
-- Optimizer statistics give num_rows; gathering them now makes the counts exact instead of waiting for the maintenance window.
EXEC DBMS_STATS.GATHER_SCHEMA_STATS('SHOP');
EXEC DBMS_STATS.GATHER_SCHEMA_STATS('INVENTORY');
EXIT
