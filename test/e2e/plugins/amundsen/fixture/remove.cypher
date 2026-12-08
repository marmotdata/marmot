// Removal: the customers table and its columns leave the graph.
MATCH (t:Table {key: 'postgres://${P}.public/customers'}) OPTIONAL MATCH (t)-[:COLUMN]->(c:Column) DETACH DELETE t, c;
