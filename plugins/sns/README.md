The SNS plugin catalogues the Amazon SNS topics of an AWS account and region, each with its owner, access policy, display name, confirmed and pending subscription counts, and tags. Subscriptions themselves are not catalogued, and no lineage is drawn to their endpoints.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "sns:ListTopics",
        "sns:GetTopicAttributes",
        "sns:ListTagsForResource"
      ],
      "Resource": "*"
    }
  ]
}
```

`sns:ListTagsForResource` is only needed with `tags_to_metadata`; a denied call logs a warning and the topic is still catalogued. A topic whose attributes cannot be read is skipped.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
