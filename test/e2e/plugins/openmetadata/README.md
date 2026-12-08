# openmetadata

OpenMetadata 1.12.15 server with MySQL 8.4 and OpenSearch 3, all from pinned images; the server runs its schema migration before it starts and has no ingestion pipeline service. Together they need about 2.5 GiB. Start-up takes one to two minutes.

The test signs in as OpenMetadata's default admin and creates what `fixture/content.json` declares through the REST API: a Postgres database service (named uniquely per run), database omshop, schema public, table orders (classification tag PII.Sensitive, column descriptions and constraints) and view order_summary (a glossary term), column-level lineage from orders to order_summary with a transformation, and the glossary holding that term. The pipeline imports only that service and maps it to the run's zone with `service_map`.

The break step changes orders' description. Removal soft-deletes order_summary: `include_deleted` defaults to false, and web/docs/docs/MRNs/index.md says an asset a pipeline stops seeing is deleted with its edges.

Limits: only database entities are covered (no topics, dashboards, pipelines, ML models, containers, drives or APIs); glossary terms are imported but the harness does not compare them; no profiles or usage.
