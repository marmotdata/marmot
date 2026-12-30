# redshift

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for AWS's own host names in `us-east-1`:
`redshift-data.us-east-1.amazonaws.com` for the Redshift Data API and `redshift.us-east-1.amazonaws.com` for the
Redshift control plane. No Redshift emulator exists, so the plugin is left to resolve AWS endpoints itself and reaches
the fake through `HTTPS_PROXY`.

Every mapping matches the SigV4 `Authorization` header's access key, `AKIAE2EREDSHIFT00001`. The Data API mappings match
`X-Amz-Target: RedshiftData.<Operation>` and the AWS JSON 1.1 content type. Each `ExecuteStatement` mapping matches
the marker comment the plugin starts every statement with (`/* marmot:<name> */`), the database, the cluster and the
statement name `marmot`, and returns a fixed statement ID. The `DescribeStatement` and `GetStatementResult` mappings
answer for that ID. The control plane mapping matches the query-protocol form body
`Action=DescribeClusters&ClusterIdentifier=e2e-analytics&Version=2012-12-01` and answers in XML.

| Statement | Database | Fixture |
|---|---|---|
| `DescribeClusters` | | `e2e-analytics`, ra3.xlplus, two nodes, one tag |
| `databases` | dev | analytics (local), awsdatacatalog (external), dev (local), sales_share (shared) |
| `tables` | dev | orders, customers, big_orders (view), daily_sales (materialised view) and its `mv_tbl__` storage table, orders_lb (late-binding view), spectrum.events (external), dev.public.scratch, sales_share.public.products |
| `columns` | dev | two pages, joined by `NextToken` |
| `relations`, `foreign_keys`, `materialized_views`, `view_definitions`, `view_reads`, `late_binding_columns` | analytics | distribution styles, the key from `orders` to `customers`, refresh settings (padded `CHAR` values), definitions, the tables views read and late-binding columns |
| `external_schemas`, `external_tables`, `external_columns` | analytics | spectrum backed by the Glue database e2e_lake, events on `s3://e2e-lake-events/events/` |
| `table_lineage` | analytics | customers into orders, and one table ID nothing catalogues |

`fixture/remove` drops big_orders from the table, column and view definition results. `fixture/break` rewrites the
comment on orders.

Sources: the Redshift Data API reference (https://docs.aws.amazon.com/redshift-data/latest/APIReference/) and the
Amazon Redshift API reference (https://docs.aws.amazon.com/redshift/latest/APIReference/), checked against the request
and response snapshots shipped with the AWS SDK for Go v2 (`service/redshiftdata`, `service/redshift`). Row shapes and
value types follow the system view pages of the Amazon Redshift Database Developer Guide. Check these when updating
the fake.
