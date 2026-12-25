The Neo4j plugin catalogues a Neo4j server over Bolt: each database, and in it every node label and relationship type with its properties as columns and its constraints and indexes. A property is required when every node with the label, or every relationship of the type, has it, or a constraint demands it. Each database contains its labels and relationship types, and each relationship type references the labels at its two ends, so the lineage view draws the graph's schema. Which end is which is kept in the type's patterns, such as `(:Person)-[:WORKS_AT]->(:Company)`. Node and relationship counts are left out, since they change with every write.

The plugin also runs read-only Cypher queries, previews the nodes of a label, and offers tools to inspect indexes and to create or drop the range indexes it names `marmot_<label>_<property>`.

## Supported versions

Neo4j 5 and later, Community or Enterprise, self-managed or Aura. APOC is not needed. Composite databases are skipped, as they only hold aliases to databases catalogued where they live.

## Required permissions

The user needs to read each database's schema and to list databases, which the built-in `reader` role covers. For data queries and previews it also needs to read the nodes and relationships involved:

```cypher
CREATE USER marmot SET PASSWORD 'change-me' CHANGE NOT REQUIRED;
GRANT ROLE reader TO marmot;
```

To let tools create and drop indexes, list the databases in `writable_databases` and give the user index management there:

```cypher
GRANT INDEX MANAGEMENT ON DATABASE neo4j TO marmot_indexer;
GRANT ROLE marmot_indexer TO marmot;
```

On Community, which has no roles, use a user that can read the databases you catalogue.

## Data queries

Queries run in a read transaction on a read session, so the server refuses any write. Before that, statements that create, merge, set, remove or delete, load CSV, or call procedures other than the schema procedures (`db.labels`, `db.relationshipTypes`, `db.propertyKeys` and `db.schema.*`) are refused, and Neo4j's own plan must call the statement read-only. Functions that run a statement of their own, read files or addresses, or send data to a provider, such as `apoc.cypher.*`, `apoc.load.*` and `genai.*`, are refused too. Neo4j's plan does not say what a function reads, so a query that calls your own functions, or others such as `gds.util.asNode`, needs access to the whole source. That is not so for Neo4j's own functions, `gds.similarity.*` and those of APOC that only compute. A leading `USE` picks the database; otherwise queries run on `query_database`, or the user's home database. Each transaction's metadata names the Marmot user who ran it, as shown by `SHOW TRANSACTIONS`.

## Naming

Assets are named `database.name`, for example `mrn://asset/node-label/neo4j/movies.person` and `mrn://asset/relationship-type/neo4j/movies.acted_in`. MRNs are lower case, so two labels differing only in case share one asset; the plugin keeps the first in name order.

Which labels a relationship type connects comes from Neo4j's statistics, which count a type's start labels and end labels separately. A type joining `Person` to `Company` and `Robot` to `Factory` therefore also lists `Person` to `Factory`.
