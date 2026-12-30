The Kestra plugin catalogues each Kestra namespace that holds flows, and each flow as a pipeline. It draws lineage from a namespace to its flows, from a flow to each flow it starts with a `Subflow` or `ForEachItem` task, from a flow to each flow whose `Flow` trigger waits on it, and between flows and the tables and buckets their tasks name outright. Executions change from one run to the next, so they are kept out of the catalog; the tools read them.

## Supported versions

Kestra 1.0 and later, open-source or Enterprise. Deleted flows are left out, and disabled flows are catalogued as disabled.

## Required permissions

For Kestra's basic authentication, use the email address and password from `kestra.server.basic-auth`; for Kestra Enterprise, an API token. Discovery and the read tools need permission to read flows and executions. The write tools need permission to create and update executions and to update flows. An execution the plugin starts carries the labels `marmot.origin` (the task run, chat turn or MCP call) and `marmot.identity` (the person behind it), and Kestra records disabling and enabling as a new revision of the flow.

## Naming

A namespace holds dots, so in a flow's MRN it is quoted as one level, as in `mrn://asset/pipeline/kestra/"company.team".orders`.

Data lineage comes from the flow definition, never from running it, and only from task types whose dataset is an explicit property: PostgreSQL `Batch`, `CopyIn` and `CopyOut` (with `table` set), MySQL `Batch`, and S3 `Upload`, `Download` and `Downloads`. SQL in a `Query` or `Queries` task is never parsed, and a property that holds a template such as `{{ secret('PG_URL') }}` gives no lineage. Tables are named the way their own plugin names them: PostgreSQL as `<database>.<schema>.<table>`, with the database from the JDBC URL and the schema `public` when the table name has none, and MySQL as `<database>.<table>`. A quoted table name, or a JDBC URL with several hosts, gives no lineage. Table MRNs carry the host and port of the JDBC URL as a hint, which Marmot resolves to the zone bound to that address, and a bucket reached through `endpointOverride`, such as MinIO, carries that endpoint too.

## Limits

Plugin defaults declared in the flow fill a URL or table the task leaves out, but defaults set on a namespace or on the server are not visible through the API, so a task relying on them gives no lineage. Kestra Enterprise's own asset lineage is not read. Flow-to-flow lineage is only drawn between flows the same run catalogues. A read that fails fails the run, so a denied read never empties the catalog.
