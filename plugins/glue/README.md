The Glue plugin catalogues the AWS Glue Data Catalog's databases and tables, with their schemas, and Glue jobs and crawlers with their configuration and schedules. Iceberg tables are skipped: catalogue them with the Iceberg plugin. For workflows, their steps and run history, use the Glue Pipelines plugin alongside this one.

Each database contains its tables, and a table whose data lives in S3 is fed by its bucket. A table a crawler read through a connection, such as a PostgreSQL or Redshift table, or a DynamoDB table, is fed by that table as its own plugin names it. These links carry no zone, so they meet the S3 and database assets of pipelines that set none. Jobs draw no lineage, because Glue does not say which tables a job's script reads or writes.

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

Tools and triggers need more than discovery. Add these when you switch some of them on:

- `start_job_run`: `glue:GetJob`, `glue:GetJobRuns` and `glue:StartJobRun`.
- `stop_job_run`: `glue:GetJobRun` and `glue:BatchStopJobRun`.
- `start_crawler` and `stop_crawler`: `glue:GetCrawler`, with `glue:StartCrawler` or `glue:StopCrawler`.
- `get_job_run`: `glue:GetJobRun`.
- The `job_run_failed` trigger: `glue:GetJobRuns`. The `crawler_failed` trigger: `glue:ListCrawls`.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
