The SNS plugin catalogues the Amazon SNS topics of an AWS account and region, each with its owner, access policy, display name, confirmed and pending subscription counts, and tags. Subscriptions themselves are not catalogued: a topic `FEEDS` each SQS queue and Lambda function subscribed to it in the same account and region, and other endpoints get no edge.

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
        "sns:ListTagsForResource",
        "sns:ListSubscriptionsByTopic"
      ],
      "Resource": "*"
    }
  ]
}
```

`sns:ListTagsForResource` is only needed with `tags_to_metadata`; a denied call logs a warning and the topic is still catalogued. A topic whose attributes cannot be read is catalogued by its name only. `sns:ListSubscriptionsByTopic` is needed unless `discover_subscriptions` is off; a denied call fails the run, so the edges a run cannot read are never removed. The subscriptions tool needs `sns:ListTopics` and `sns:ListSubscriptionsByTopic`, and reads a topic only once the pipeline's `tools` settings list it.

## Naming

The edges point at the queue and function by the names the SQS and Lambda plugins give them, in the topic's zone, so they join those plugins' assets when the pipelines share a zone. Marmot records an edge once both ends are catalogued, so a topic whose queue was catalogued after it gets its edge on its next run.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
