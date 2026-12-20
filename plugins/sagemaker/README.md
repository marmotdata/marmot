The SageMaker plugin catalogues Amazon SageMaker models, inference endpoints, model registry groups, feature groups and, when turned on, training jobs with their run history. Models and model package groups are both catalogued as models, told apart by the `kind` metadata field; a registry group named the same as a deployed model resolves to the same asset.

The S3 bucket holding a model's artifact feeds the model, and a model feeds each endpoint whose production variant serves it. A training job is fed by the buckets its channels read and produces the model whose artifact it wrote. A feature group produces the Glue table its offline store is queryable through and the S3 bucket it writes to.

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

## Naming

Buckets and Glue tables belong to the S3 and Glue plugins, and Glue tables are named `<database>.<table>` as that plugin names them; Marmot drops an edge whose other end is not catalogued. Set `zone` when you catalogue more than one AWS account or region, for example `mrn://asset/model/sagemaker@prod-eu/churn-xgb`.
