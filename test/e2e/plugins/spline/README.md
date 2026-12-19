# spline

The Spline 1.0.0-RC4 REST gateway and ArangoDB 3.11.14, the last line that serves the VelocyStream protocol Spline connects with. The database is initialised by `spline-admin db-init` from the admin image of the same build, which then idles so the gateway can wait on its health.

The test posts `fixture/plans.json` (two Spark execution plans in producer model v1.2: orders-etl reads two S3 locations, joins and aggregates them and writes a third, with attribute derivations through an expression; archive-job copies that output elsewhere) and `fixture/events.json` (two orders-etl runs an hour and half an hour ago, one failed archive-job run three hours ago) through the producer API, then waits until the consumer API lists all of them, because Spline searches events through an ArangoSearch view that commits asynchronously.

The plugin's lineage points at S3 Bucket assets with zone-less MRNs, so bucket names carry a prefix unique to the run and the test creates those Bucket assets in Marmot before running the plugin. Edges between the pipelines and the buckets, column lineage included, are checked against `external_lineage.json`, because the harness compares only edges among the plugin's own assets.

The break step posts a third orders-etl run. Spline has no delete API, so removal uses its documented retention tool, `spline-admin db-prune --retain-for 2h`, which drops archive-job's only run; web/docs/docs/MRNs/index.md says the asset is deleted with the edges touching it.

Limit: run history is not compared by the harness.
