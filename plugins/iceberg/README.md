The Iceberg plugin catalogues namespaces, tables and views from an Iceberg REST catalog or the AWS Glue Data Catalog. Use it for Iceberg tables in Glue: the Glue plugin skips them.

## Required permissions for Glue

With `catalog_type: glue`, the identity needs to read the Glue catalog and the Iceberg metadata files in S3, which loading a table reads:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "glue:GetDatabases",
        "glue:GetDatabase",
        "glue:GetTables",
        "glue:GetTable"
      ],
      "Resource": "*"
    },
    {
      "Effect": "Allow",
      "Action": ["s3:GetObject"],
      "Resource": "arn:aws:s3:::<warehouse-bucket>/*"
    }
  ]
}
```

## Sign in with Marmot's identity

With the Glue catalog, choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
