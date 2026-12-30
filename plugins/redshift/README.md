The Amazon Redshift plugin catalogues one provisioned cluster or Serverless workgroup and every database its database user can see, including databases created from a datashare. In each database it catalogues tables, views, late-binding views, materialised views and Spectrum external tables. Views and materialised views get lineage, down to columns, from the tables they read, Spectrum tables get lineage from their S3 bucket and Glue table, and recent query history can add lineage between tables.

The plugin reads Redshift through the [Redshift Data API](https://docs.aws.amazon.com/redshift/latest/mgmt/data-api.html), so it needs no network path to the cluster, no driver and no password unless you choose a Secrets Manager secret. A cluster's status, a materialised view's staleness and table sizes are left out, as they move without anyone changing the object.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`. Redshift does not enforce these keys, but they say how the tables join.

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

Add `secretsmanager:GetSecretValue` on the secret when you sign in with one, `redshift:GetClusterCredentials` when you name a database user, and `redshift:PauseCluster` and `redshift:ResumeCluster` for the cluster tools. Without a secret or a named user, the plugin signs in as a database user named after the AWS identity.

The database user needs `USAGE` on the schemas to catalogue and `SELECT` on `svv_redshift_databases`, `svv_redshift_tables`, `svv_redshift_columns`, `pg_class_info`, `stv_mv_info`, `pg_views`, `svv_external_schemas`, `svv_external_tables` and `svv_external_columns`. Table lineage reads `sys_query_detail`, which shows only the user's own queries unless the user has the `sys:monitor` role or `SYSLOG ACCESS UNRESTRICTED`. Give data queries and previews a user that can only read.

To sign in with Marmot's identity instead of access keys, register your Marmot instance as an IAM OIDC identity provider (client ID `sts.amazonaws.com`) and create a role that trusts it for the pipeline's subject, `pipeline:<name>`. The form shows these steps with your pipeline's values filled in.

## Naming

Tables are named `<database>.<schema>.<table>`, lower-cased, the form ELT and BI plugins use for a Redshift table, for example `mrn://asset/table/redshift@prod-eu/analytics.public.orders` with `zone` set. The plugin tells Marmot which zone its endpoint (`<host>:5439`) belongs to, so their lineage lands on these assets. Spectrum lineage names the bucket as the S3 plugin does and, for a schema backed by the Glue Data Catalog, the Glue table as the Glue plugin does; set the Glue and S3 zones when those pipelines use one.

## Limits

A view whose definition reads a table in another database, or does not parse as Redshift SQL, gets no lineage. Any failed read, such as a system view the user may not read, fails the whole run, so a denied read never reads as a removal. Foreign keys are the exception: when they cannot be read the run goes on without them and logs a warning. So are the dependencies Redshift records for a view, without which its lineage follows its SQL alone. Data queries must be a single `SELECT` or `WITH` query; the Data API cannot say which tables a statement reads without running it, so access to a Redshift source is granted on the whole source, not on single tables. On a provisioned cluster, `STL_LOAD_ERRORS` keys errors by a table ID unique only within one database, so the `load_failed` trigger can name a table from another database whose ID matches.
