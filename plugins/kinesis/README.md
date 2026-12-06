The Kinesis plugin catalogues Amazon Kinesis Data Streams. Each stream becomes a Stream asset with its capacity mode, retention, shard and consumer counts, encryption settings and tags, and a data preview that reads the oldest retained records from the first open shard.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "kinesis:ListStreams",
        "kinesis:DescribeStreamSummary",
        "kinesis:ListShards",
        "kinesis:ListStreamConsumers",
        "kinesis:ListTagsForStream",
        "kinesis:GetShardIterator",
        "kinesis:GetRecords"
      ],
      "Resource": "*"
    }
  ]
}
```

Only `ListStreams` and `DescribeStreamSummary` are essential. `GetShardIterator` and `GetRecords` are for the data preview. `ListShards`, `ListStreamConsumers` and `ListTagsForStream` can be left out when `include_shards`, `include_consumers` or `tags_to_metadata` are off; a denied call logs a warning and the stream is still catalogued.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
