-- Four of the six orders wait, which is the number the agents have to find.
DROP TABLE IF EXISTS orders;
CREATE TABLE orders (id int PRIMARY KEY, status text NOT NULL);
INSERT INTO orders VALUES (1, 'waiting'), (2, 'sent'), (3, 'waiting'), (4, 'waiting'), (5, 'sent'), (6, 'waiting');
