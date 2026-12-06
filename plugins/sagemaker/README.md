The SageMaker plugin catalogues Amazon SageMaker models, inference endpoints, model registry groups, feature groups and, when turned on, training jobs with their run history. Models and model package groups are both catalogued as Models, told apart by the `kind` metadata field; a registry group named the same as a deployed model resolves to the same asset.

| Edge | Meaning |
|------|---------|
| S3 bucket FEEDS model | The bucket holding the model artifact |
| Model FEEDS endpoint | A production variant serves the model |
| S3 bucket FEEDS training job | A training channel reads from the bucket |
| Training job PRODUCES model | The model's artifact is the one the job wrote |
| Feature group PRODUCES Glue table | The offline store is queryable through the table |
| Feature group PRODUCES S3 bucket | The offline store writes to the bucket |

Buckets and Glue tables belong to the S3 and Glue plugins, and Glue tables are named `<database>.<table>` as that plugin names them. Marmot drops an edge whose other end is not catalogued. Set `zone` when you catalogue more than one AWS account or region; it becomes part of every MRN the plugin owns, for example `mrn://asset/model/sagemaker@prod-eu/churn-xgb`.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "sagemaker:ListModels",
        "sagemaker:DescribeModel",
        "sagemaker:ListEndpoints",
        "sagemaker:DescribeEndpoint",
        "sagemaker:DescribeEndpointConfig",
        "sagemaker:ListModelPackageGroups",
        "sagemaker:DescribeModelPackageGroup",
        "sagemaker:ListModelPackages",
        "sagemaker:DescribeModelPackage",
        "sagemaker:ListFeatureGroups",
        "sagemaker:DescribeFeatureGroup",
        "sagemaker:ListTrainingJobs",
        "sagemaker:DescribeTrainingJob",
        "sagemaker:ListTags"
      ],
      "Resource": "*"
    }
  ]
}
```

Only `sagemaker:ListModels` and `sagemaker:DescribeModel` are essential. If any other kind cannot be read, the run logs a warning and carries on without it. `sagemaker:ListTags` is only needed with `tags_to_metadata`.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
