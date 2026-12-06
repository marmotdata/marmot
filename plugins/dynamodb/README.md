The DynamoDB plugin catalogues the tables in one AWS account and region, with each table's key schema, billing mode, secondary indexes, encryption, TTL, point-in-time recovery, streams and tags.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "dynamodb:ListTables",
        "dynamodb:DescribeTable",
        "dynamodb:DescribeTimeToLive",
        "dynamodb:DescribeContinuousBackups",
        "dynamodb:ListTagsOfResource"
      ],
      "Resource": "*"
    }
  ]
}
```

`dynamodb:ListTables` and `dynamodb:DescribeTable` alone are enough for the tables; the others add TTL, point-in-time recovery and tags.

## Sign in with Marmot's identity

Instead of access keys, the pipeline can assume an IAM role with Marmot's identity. Register your Marmot instance as an IAM OIDC identity provider (client id `sts.amazonaws.com`) and create a role that trusts it for the pipeline's subject, `pipeline:<name>`. The Connect step shows these steps with your pipeline's values filled in.
