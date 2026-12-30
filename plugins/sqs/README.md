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

`sqs:ListQueueTags` is only needed with `tags_to_metadata`; a denied call logs a warning and the queue is still catalogued. A queue whose attributes cannot be read is catalogued by its name only.

The tools and the `dlq_not_empty` trigger need `sqs:GetQueueUrl` and `sqs:GetQueueAttributes`. A redrive also needs `sqs:StartMessageMoveTask` with `sqs:ReceiveMessage` and `sqs:DeleteMessage` on the dead letter queue and `sqs:SendMessage` on the queue it moves messages to; a purge needs `sqs:PurgeQueue`. A queue encrypted with a customer managed KMS key also needs `kms:Decrypt` and `kms:GenerateDataKey` on that key for a redrive. No tool touches a queue until the pipeline's `tools` settings list it, and every write is written to the plugin's log with the task run, chat turn or MCP call and person behind it.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
