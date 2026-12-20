# kestra

A standalone Kestra 2.1.1 server (`kestra server local`, in-memory H2) built from the pinned `kestra/kestra:v2.1.1-slim` image. The slim image bundles no plugins, so `fixture/Dockerfile` adds the `plugin-jdbc-postgres` 4.1.3 jar from Maven Central, pinned by its SHA-256, for the fixture's PostgreSQL `Batch` and `CopyOut` tasks. `fixture/application.yml` sets basic authentication and turns off tutorial flows, plugin auto-install and usage reports, so the instance makes no outside calls.

The test seeds the flows in `fixture/flows` through the REST API: `marmot.sales` holds extract_orders (labels, typed inputs, a CopyOut from a PostgreSQL table, a Subflow call to load_orders, an enabled and a disabled schedule) and load_orders (a PostgreSQL Batch inside a Parallel task, a Query, an errors branch); `marmot.ops` holds notify_on_load (disabled, started by a Flow trigger on load_orders), flaky and slow; `marmot.tmp` holds cleanup. `fixture/break.yml` replaces load_orders with another description; `fixture/remove.json` lists the flow the removal step deletes.

Removal asserts what web/docs/docs/MRNs/index.md documents: deleting the only flow of `marmot.tmp` deletes its Pipeline and the Namespace with their edges.

Limits: no PostgreSQL runs, so the two data lineage edges go to tables nothing catalogues and are listed as unresolved. Executions are not part of discovery, so the tools and the trigger are tested in the plugin module (`kestra/live_test.go` runs against this fixture when `KESTRA_TEST_URL` is set).
