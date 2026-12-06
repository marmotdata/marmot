The Lambda plugin catalogues AWS Lambda functions with their runtime, memory, timeout, VPC configuration, layers, tracing and tags.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["lambda:ListFunctions", "lambda:ListTags"],
      "Resource": "*"
    }
  ]
}
```

`lambda:ListTags` is only needed for tags; a denied call logs a warning and the function is still catalogued.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
