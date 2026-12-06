The Athena plugin catalogues Athena's data catalogs, workgroups and saved queries, and the databases, tables and views Athena queries.

Athena keeps no catalogue of its own: the tables it queries live in the Glue Data Catalog. Databases, tables and views are therefore filed under the `Glue` provider with the same names the Glue plugin uses, so an Athena run and a Glue run land on one asset. Names are the full path, `<database>.<table>` for the default `AwsDataCatalog` and `<catalog>.<database>.<table>` for any other catalog. Set `zone` to tell two accounts or regions apart (a name you choose, not a cloud availability zone); it becomes part of every MRN, for example `mrn://asset/table/glue@prod-eu/shop.orders`, and must match the `zone` set on the Glue plugin for the two to share assets. Workgroups, saved queries and data catalogs are Athena's own objects and are filed under `Athena`.

Databases and tables are read through the Athena metadata API, which also serves federated catalogs. When that API does not answer for a Glue-backed catalog, the plugin reads the Glue Data Catalog directly instead. Set `metadata_api` to `athena` or `glue` to pin the choice.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "athena:ListDataCatalogs",
        "athena:GetDataCatalog",
        "athena:ListDatabases",
        "athena:ListTableMetadata",
        "athena:ListWorkGroups",
        "athena:GetWorkGroup",
        "athena:ListNamedQueries",
        "athena:BatchGetNamedQuery",
        "athena:GetNamedQuery",
        "athena:ListTagsForResource",
        "glue:GetDatabases",
        "glue:GetTables",
        "sts:GetCallerIdentity"
      ],
      "Resource": "*"
    }
  ]
}
```

For databases and tables alone, `athena:ListDataCatalogs`, `athena:ListDatabases` and `athena:ListTableMetadata` are enough. `sts:GetCallerIdentity` is only needed with `tags_to_metadata`, because Athena does not return workgroup or catalog ARNs and the plugin builds them from the account id.

## Sign in with Marmot's identity

Instead of access keys, the pipeline can assume an IAM role with Marmot's identity. Register your Marmot instance as an IAM OIDC identity provider (client id `sts.amazonaws.com`) and create a role that trusts it for the pipeline's subject, `pipeline:<name>`. The Connect step shows these steps with your pipeline's values filled in.

## Limits

Query history is not read, so this plugin produces no usage statistics or query-derived table-to-table lineage.
