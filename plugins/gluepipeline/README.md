The Glue Pipelines plugin catalogues AWS Glue workflows as Pipelines and their steps as Tasks, with the run history of the workflows, jobs and crawlers in the account.

It shares the Glue provider with the Glue plugin, so a workflow step links to the job or crawler asset that plugin already created. This plugin creates no Job, Crawler, Database or Bucket assets, only the lineage and run history that point at them.

A workflow is `mrn://asset/pipeline/glue/<workflow>` and a step is `mrn://asset/task/glue/<workflow>.<step>`. When you run more than one AWS account, set the same `zone` on this plugin and on the Glue plugin so the steps find their jobs.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "glue:ListWorkflows",
        "glue:BatchGetWorkflows",
        "glue:GetWorkflowRuns",
        "glue:ListJobs",
        "glue:BatchGetJobs",
        "glue:GetJobRuns",
        "glue:ListTriggers",
        "glue:BatchGetTriggers",
        "glue:GetCrawlers",
        "glue:ListCrawls",
        "glue:GetTags",
        "sts:GetCallerIdentity"
      ],
      "Resource": "*"
    }
  ]
}
```

`glue:GetTags` and `sts:GetCallerIdentity` are only needed for tags; without them the run skips tags.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
