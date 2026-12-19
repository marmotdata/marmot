# amundsen

Neo4j 2026.11.0 community from the pinned image. The plugin reads Amundsen's metadata graph straight from Neo4j, so no other Amundsen service runs.

`fixture/graph.cypher` writes the graph the way Amundsen's databuilder models do (node labels, keys, properties and relation types from amundsen-databuilder 7.5.1): a PostgreSQL cluster with tables orders (description, programmatic description, tag, badge, column descriptions, owner, read count, last-updated time) and customers, a view order_summary with table and column lineage from both, and a Superset dashboard group with one dashboard (description, tag, last successful run, a query with two charts, the orders table behind it). `${P}` in the Cypher files is replaced with a name unique to the run, because the plugin projects Amundsen entries onto their source systems' MRNs, which carry no zone.

The pipeline connects without TLS (`encrypted: false`) and sets `amundsen_url` so links are covered. `fixture/break.cypher` removes orders' tag. `fixture/remove.cypher` deletes customers and its columns; web/docs/docs/MRNs/index.md says an asset nothing describes any more is deleted with its edges.

Limit: usage counts become statistics, which the harness does not compare.
