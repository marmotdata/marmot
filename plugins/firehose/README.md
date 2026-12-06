The Firehose plugin catalogues Amazon Data Firehose delivery streams with their configuration and destination settings, and links each stream to the Kinesis stream or Kafka topic it reads from and the tables and buckets it writes to.

Firehose creates no assets for those systems: every edge points at an asset another plugin catalogues, so run the Kinesis, Kafka, S3, Glue, Redshift, OpenSearch, Snowflake or Iceberg plugin alongside this one to see them.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "firehose:ListDeliveryStreams",
        "firehose:DescribeDeliveryStream",
        "firehose:ListTagsForDeliveryStream"
      ],
      "Resource": "*"
    }
  ]
}
```

`firehose:ListTagsForDeliveryStream` is only needed for tags.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
