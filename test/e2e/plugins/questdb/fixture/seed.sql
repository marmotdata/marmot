-- Fixture for the questdb plugin test, sent one statement at a time to the HTTP /exec endpoint, so each statement ends with a semicolon at the end of a line. Every object here appears in expected.json; change both together.
CREATE TABLE trades (ts TIMESTAMP, symbol SYMBOL CAPACITY 256 CACHE INDEX, price DOUBLE, amount DOUBLE) TIMESTAMP(ts) PARTITION BY DAY TTL 30 DAYS WAL DEDUP UPSERT KEYS(ts, symbol);
CREATE TABLE quotes (ts TIMESTAMP, symbol SYMBOL, bid DOUBLE) TIMESTAMP(ts) PARTITION BY MONTH BYPASS WAL;
CREATE TABLE instruments (symbol STRING, name VARCHAR);
INSERT INTO trades VALUES ('2026-01-01T10:00:00.000000Z', 'BTC', 100.5, 1.0), ('2026-01-01T11:30:00.000000Z', 'ETH', 20.25, 3.0), ('2026-01-02T09:15:00.000000Z', 'BTC', 101.0, 0.5);
INSERT INTO quotes VALUES ('2026-01-01T10:00:00.000000Z', 'BTC', 100.0), ('2026-02-01T10:00:00.000000Z', 'ETH', 20.0);
INSERT INTO instruments VALUES ('BTC', 'Bitcoin'), ('ETH', 'Ether');
CREATE VIEW expensive_trades AS (SELECT ts, symbol, price FROM trades WHERE price > 100);
CREATE MATERIALIZED VIEW trades_hourly AS (SELECT ts, symbol, avg(price) AS avg_price FROM trades SAMPLE BY 1h) PARTITION BY DAY;
