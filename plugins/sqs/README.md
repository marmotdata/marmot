The SQS plugin catalogues the Amazon SQS queues of an AWS account and region, each with its attributes and tags. With `discover_dlq` on, a queue is linked to its dead letter queue by a `DLQ` edge, read from its redrive policy. Both queues must be discovered in the same run, so a dead letter queue in another account or region gets no edge.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "sqs:ListQueues",
        "sqs:GetQueueAttributes",
        "sqs:ListQueueTags"
      ],
      "Resource": "*"
    }
  ]
}
```

`sqs:ListQueueTags` is only needed with `tags_to_metadata`; a denied call logs a warning and the queue is still catalogued. A queue whose attributes cannot be read is skipped.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
