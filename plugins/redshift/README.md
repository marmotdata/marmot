The Amazon Redshift plugin catalogues one provisioned cluster or Serverless workgroup and every database its database user can see, including databases created from a datashare. In each database it catalogues tables, views, late-binding views, materialised views and Spectrum external tables. Views and materialised views get lineage from the tables they read, and Spectrum tables get lineage from their S3 bucket and Glue table. Recent query history can add lineage between tables.

The plugin reads Redshift through the [Redshift Data API](https://docs.aws.amazon.com/redshift/latest/mgmt/data-api.html), so it needs no network path to the cluster, no driver and no password unless you choose a Secrets Manager secret. The cluster and workgroup details come from the Redshift and Redshift Serverless APIs.

| Asset | MRN | Lineage |
|---|---|---|
| Cluster | `mrn://asset/cluster/redshift/<cluster-identifier>` | `CONTAINS` each database |
| Workgroup | `mrn://asset/workgroup/redshift/<workgroup-name>` | `CONTAINS` each database |
| Database | `mrn://asset/database/redshift/<database>` | `CONTAINS` each table and view |
| Table, external table | `mrn://asset/table/redshift/<database>.<schema>.<table>` | `FEEDS` from its S3 bucket and Glue table (external tables); `FEEDS` from tables in query history (with `table_lineage`) |
| View, late-binding view, materialised view | `mrn://asset/view/redshift/<database>.<schema>.<view>` | `DEPENDS_ON` from each table or view it reads, with column lineage |

The plugin lower-cases every name. ELT and BI plugins use the same table form when they name a Redshift table. The plugin also tells Marmot which zone its endpoint (`<host>:5439`) belongs to, so their lineage lands on these assets. Set `zone` to tell two clusters apart: it becomes part of every MRN, for example `mrn://asset/table/redshift@prod-eu/analytics.public.orders`.

Metadata holds what stays put between runs: distribution style, distribution and sort keys, column encodings and comments, a materialised view's refresh settings, an external table's location and format. A cluster's status, a materialised view's staleness and table sizes move without anyone changing the object, so they are left out.

## Signing in

The plugin signs in to AWS with the `credentials` settings: a role assumed with Marmot's identity, access keys, a profile or the default credential chain. To the database it signs in one of three ways:

| Setting | Signs in as |
|---|---|
| Neither of the two below | A database user named after the AWS identity, with temporary credentials (`redshift:GetClusterCredentialsWithIAM` or `redshift-serverless:GetCredentials`) |
| `db_user` | That database user, with temporary credentials (`redshift:GetClusterCredentials`), on provisioned clusters only |
| `secret_arn` | The user name and password in that Secrets Manager secret |

### Sign in with Marmot's identity

Instead of access keys, the pipeline can assume an IAM role with Marmot's identity. Register your Marmot instance as an IAM OIDC identity provider (client id `sts.amazonaws.com`) and create a role that trusts it for the pipeline's subject, `pipeline:<name>`. The Connect step shows these steps with your pipeline's values filled in.

## Required permissions

The AWS identity needs:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "redshift-data:ExecuteStatement",
        "redshift-data:DescribeStatement",
        "redshift-data:GetStatementResult",
        "redshift:DescribeClusters",
        "redshift:GetClusterCredentialsWithIAM",
        "redshift-serverless:GetWorkgroup",
        "redshift-serverless:GetNamespace",
        "redshift-serverless:GetCredentials",
        "redshift-serverless:ListTagsForResource"
      ],
      "Resource": "*"
    }
  ]
}
```

Add `secretsmanager:GetSecretValue` on the secret with `secret_arn`, `redshift:GetClusterCredentials` with `db_user`, and `redshift:PauseCluster` and `redshift:ResumeCluster` for the cluster tools.

The database user needs `USAGE` on the schemas to catalog and `SELECT` on the system views the plugin reads: `svv_redshift_databases`, `svv_redshift_tables`, `svv_redshift_columns`, `pg_class_info`, `stv_mv_info`, `pg_views`, `svv_external_schemas`, `svv_external_tables` and `svv_external_columns`. Table lineage reads `sys_query_detail`, which shows only the user's own queries unless the user has the `sys:monitor` role or `SYSLOG ACCESS UNRESTRICTED`. Give data queries and previews a user that can only read.

## Configuration

```yaml
cluster_identifier: "analytics-prod"
database: "dev"
credentials:
  region: "eu-west-1"
  role_arn: "arn:aws:iam::123456789012:role/marmot-redshift"
exclude_schemas:
  - "staging"
tags:
  - "redshift"
```

| Setting | Default | What it does |
|---|---|---|
| `cluster_identifier` | | The provisioned cluster to catalog; set this or `workgroup_name` |
| `workgroup_name` | | The Serverless workgroup to catalog |
| `database` | `dev` | Database the plugin connects to; every database the user can see is read from it |
| `secret_arn` | | Secrets Manager secret holding the database user and password |
| `db_user` | | Database user to get temporary credentials for, provisioned clusters only |
| `databases` | all | Databases to catalog |
| `exclude_databases` | | Databases to skip |
| `exclude_schemas` | | Schemas to skip in every database; system schemas are always skipped |
| `include_columns` | `true` | Read the columns of tables and views |
| `include_external_tables` | `true` | Catalog Spectrum external tables with lineage from their bucket and Glue table |
| `discover_view_lineage` | `true` | Parse view and materialised view definitions into lineage |
| `table_lineage` | `false` | Read query history for lineage between tables |
| `table_lineage_days` | `7` | How many days of query history to read, 1 to 30 |
| `glue_zone` | | Zone of the Glue pipeline, so Spectrum lineage lands on its tables |
| `s3_zone` | | Zone of the S3 pipeline, so Spectrum lineage lands on its buckets |
| `query_database` | `database` | Database data queries run against |
| `tags_to_metadata` | `false` | Copy the cluster's or workgroup's AWS tags into metadata |
| `tools.clusters` | | Clusters the cluster tools may pause and resume |
| `tools.schemas` | | Schemas, as `database.schema`, whose materialised views tools may refresh |

## Lineage

View lineage comes from each view's definition, parsed as Redshift SQL. A late-binding view or materialised view whose definition reads a table in another database, or that does not parse, gets no edge, and the run goes on. Spectrum lineage names the bucket as the S3 plugin does. For a schema backed by the Glue Data Catalog it also names the Glue table as the Glue plugin does. Set `glue_zone` and `s3_zone` when those pipelines use a zone.

Table lineage reads statements in `sys_query_detail` that scanned one table while inserting into another over the last `table_lineage_days`. An edge appears once such a statement runs and leaves once it falls out of the window, so turn it on only when that is what you want to see. It covers tables in local databases only.

## Data queries and previews

Data queries run on `query_database` through the Data API. Each must be a single `SELECT` or `WITH` query that names no keyword that writes, such as `INSERT` or `SELECT INTO`; anything else is refused before it reaches Redshift. The Data API cannot say which tables a statement reads without running it, so access to a Redshift source is granted on the whole source, not on single tables. A preview reads the first 20 rows of a table, a datashare table by its three-part name from `database`.

## Removal and failures

A table, view or database that Redshift stops listing is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as a system view the user may not read or a database the user lost access to. A denied read therefore never wipes metadata or reads as a removal.

## Tools

Tools run only in a runner that allows them. Reads need nothing beyond the sign-in.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `get_statement` | Nothing: a Data API statement's status, error, timings and SQL | Read | |
| `list_load_errors` | Nothing: a table's recent `COPY` errors, without the raw values that failed | Read | |
| `pause_cluster` | Pauses an available cluster in `tools.clusters` | Costly | `resume_cluster` |
| `resume_cluster` | Resumes a paused cluster in `tools.clusters` | Costly | `pause_cluster` |
| `refresh_materialized_view` | Refreshes a materialised view in a schema in `tools.schemas` | Bounded, self-healing | |

Each change is planned first. Execution reads the target again and refuses when it changed since the plan, such as a cluster someone paused in between or a view refreshed since. A statement a tool runs is named after its task run in the Data API's statement list. Load error reasons, file names, SQL and statement errors come back marked untrusted.

## Trigger

The `load_failed` trigger watches one database's load error log, `STL_LOAD_ERRORS` on a provisioned cluster and `SYS_LOAD_ERROR_DETAIL` on Serverless, from when the watch starts. It fires once per `COPY` that recorded errors, naming the table, the load's query ID, the error count and the first error code. The first reason comes only as untrusted detail. Set `tables` to watch only some tables.

## Limits

On a provisioned cluster `STL_LOAD_ERRORS` holds the errors of every database, keyed by a table ID that is unique only within one database. The trigger can therefore name a table from another database whose ID matches.
