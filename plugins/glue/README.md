The Glue plugin catalogues the AWS Glue Data Catalog's databases and tables, with their schemas, and Glue jobs and crawlers with their configuration and schedules. Iceberg tables are skipped: catalogue them with the Iceberg plugin. For workflows, their steps and run history, use the Glue Pipelines plugin alongside this one.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "glue:GetJobs",
        "glue:GetDatabases",
        "glue:GetTables",
        "glue:GetCrawlers"
      ],
      "Resource": "*"
    }
  ]
}
```

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
