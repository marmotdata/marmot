-- Fixture for the mssql plugin test, run by sqlcmd as sa. Every object here appears in expected.json; change both together.
CREATE DATABASE shop;
GO
USE shop;
GO
CREATE SCHEMA sales;
GO
EXEC sp_addextendedproperty 'MS_Description', 'Order taking', 'SCHEMA', 'sales';
GO
CREATE TABLE dbo.customers (
    id INT IDENTITY(1,1) PRIMARY KEY,
    email NVARCHAR(255) NOT NULL,
    name VARCHAR(100) NULL,
    email_domain AS SUBSTRING(email, CHARINDEX('@', email) + 1, 255) PERSISTED
);
EXEC sp_addextendedproperty 'MS_Description', 'People who place orders', 'SCHEMA', 'dbo', 'TABLE', 'customers';
EXEC sp_addextendedproperty 'MS_Description', 'Login email', 'SCHEMA', 'dbo', 'TABLE', 'customers', 'COLUMN', 'email';
CREATE TABLE sales.orders (
    id INT PRIMARY KEY,
    customer_id INT NOT NULL CONSTRAINT fk_orders_customer REFERENCES dbo.customers (id),
    status VARCHAR(20) NOT NULL DEFAULT 'new',
    placed_at DATETIME2(3) NOT NULL DEFAULT SYSUTCDATETIME(),
    total DECIMAL(10,2) NULL
);
CREATE TABLE sales.order_items (
    order_id INT NOT NULL CONSTRAINT fk_items_order REFERENCES sales.orders (id),
    sku CHAR(8) NOT NULL,
    quantity INT NOT NULL DEFAULT 1,
    PRIMARY KEY (order_id, sku)
);
-- A key to its own table over two columns: in the metadata, and no edge.
CREATE TABLE sales.shifts (
    slot INT NOT NULL,
    site INT NOT NULL,
    previous_slot INT NULL,
    PRIMARY KEY (site, slot),
    CONSTRAINT fk_shifts_previous FOREIGN KEY (site, previous_slot) REFERENCES sales.shifts (site, slot)
);
GO
CREATE VIEW sales.order_summary AS
SELECT o.id AS order_id, o.customer_id, SUM(i.quantity) AS items
FROM sales.orders o
JOIN sales.order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;
GO
CREATE VIEW dbo.customer_emails (customer_id, email) AS
SELECT id, email FROM dbo.customers;
GO
CREATE PROCEDURE sales.close_order @id INT AS
UPDATE sales.orders SET status = 'closed' WHERE id = @id;
GO
CREATE FUNCTION dbo.domain_of (@email NVARCHAR(255)) RETURNS NVARCHAR(255) AS
BEGIN
    RETURN SUBSTRING(@email, CHARINDEX('@', @email) + 1, 255);
END;
GO
INSERT INTO dbo.customers (email, name) VALUES ('ada@example.com', 'Ada'), ('bo@example.com', NULL);
INSERT INTO sales.orders (id, customer_id) VALUES (1, 1), (2, 2);
INSERT INTO sales.order_items (order_id, sku, quantity) VALUES (1, 'SKU-1', 2), (2, 'SKU-2', 1);
GO
-- analytics sorts before shop, so its references into shop only resolve once every database has been read: a view over a table in shop and a procedure that reads shop and writes its own table.
CREATE DATABASE analytics;
GO
USE analytics;
GO
CREATE TABLE dbo.daily_orders (
    day DATE NOT NULL PRIMARY KEY,
    orders INT NOT NULL
);
GO
CREATE VIEW dbo.shop_orders AS
SELECT o.id, o.status FROM shop.sales.orders o;
GO
CREATE PROCEDURE dbo.load_daily_orders AS
INSERT INTO dbo.daily_orders (day, orders)
SELECT CAST(placed_at AS DATE), COUNT(*) FROM shop.sales.orders GROUP BY CAST(placed_at AS DATE);
GO
-- The login the query and tool checks use: it may read and plan queries, and nothing else.
USE master;
GO
CREATE LOGIN catalog_reader WITH PASSWORD = 'E2e-Reader-Pass1', CHECK_POLICY = OFF;
GO
USE shop;
GO
CREATE USER catalog_reader FOR LOGIN catalog_reader;
ALTER ROLE db_datareader ADD MEMBER catalog_reader;
GRANT VIEW DEFINITION TO catalog_reader;
GRANT SHOWPLAN TO catalog_reader;
GO
