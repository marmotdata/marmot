-- The removal step: the view and the table it reads go; their assets and order_items' foreign key edges must go with them.
DROP VIEW order_totals;
DROP TABLE order_items;
