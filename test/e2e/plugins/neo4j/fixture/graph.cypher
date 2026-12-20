// Seed: a small shop graph. The stack may be reused, so the graph and every index the test makes are cleared first.
MATCH (n) DETACH DELETE n;
DROP CONSTRAINT company_name IF EXISTS;
DROP INDEX person_name IF EXISTS;
DROP INDEX product_title IF EXISTS;
DROP INDEX bought_at IF EXISTS;
DROP INDEX marmot_Product_sku IF EXISTS;
CREATE CONSTRAINT company_name FOR (c:Company) REQUIRE c.name IS UNIQUE;
CREATE INDEX person_name FOR (p:Person) ON (p.name);
CREATE TEXT INDEX product_title FOR (p:Product) ON (p.title);
CREATE INDEX bought_at FOR ()-[b:BOUGHT]-() ON (b.at);
CREATE (ada:Person {name: 'Ada', born: 1815}),
       (bob:Person:Employee {name: 'Bob', employee_id: 'E1'}),
       (acme:Company {name: 'Acme', founded: date('1990-01-01')}),
       (anvil:Product {sku: 'S1', title: 'Anvil', price: 9.5}),
       (rope:Product {sku: 'S2', title: 'Rope', price: 3.25}),
       (:Tag {name: 'clearance'}),
       (ada)-[:KNOWS {since: 2001}]->(bob),
       (bob)-[:WORKS_AT {role: 'engineer'}]->(acme),
       (acme)-[:MAKES]->(anvil),
       (acme)-[:MAKES]->(rope),
       (ada)-[:BOUGHT {at: datetime('2026-01-01T09:00:00Z'), quantity: 2}]->(anvil);
