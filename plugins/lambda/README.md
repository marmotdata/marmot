The Lambda plugin catalogues AWS Lambda functions with their runtime, memory, timeout, VPC configuration, layers, tracing and tags. Each event source mapping draws a `FEEDS` edge to its function from the SQS queue, Kinesis stream, DynamoDB table (for its stream) or Kafka topics it reads. A function `FEEDS` the destination of its successful asynchronous invocations, and has a `DLQ` edge to its dead letter queue and to where failed events go. Destinations may be SQS queues, SNS topics, other functions or S3 buckets; Amazon MQ, DocumentDB and EventBridge get no edge. Destinations are read from the function's own asynchronous invocation settings, so ones set only on a version or alias get no edge.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "lambda:ListFunctions",
        "lambda:ListTags",
        "lambda:ListEventSourceMappings",
        "lambda:GetFunctionEventInvokeConfig"
      ],
      "Resource": "*"
    }
  ]
}
```

`lambda:ListTags` is only needed for tags; a denied call logs a warning and the function is still catalogued. `lambda:ListEventSourceMappings` and `lambda:GetFunctionEventInvokeConfig` are needed unless `discover_lineage` is off; a denied call fails the run, so the edges a run cannot read are never removed.

The tools need `lambda:GetFunction`, `lambda:GetFunctionConcurrency` and `lambda:ListEventSourceMappings` to read, and `lambda:PutFunctionConcurrency` and `lambda:DeleteFunctionConcurrency` to set and remove a reservation. The `function_state_failed` trigger needs `lambda:GetFunctionConfiguration`. No tool touches a function until the pipeline's `tools` settings list it, and every write is written to the plugin's log with the task run, chat turn or MCP call and person behind it.

## Naming

Edges point at queues, topics, streams, tables and buckets by the names their own plugins give them, in the function's zone, so they join those plugins' assets when the pipelines share a zone; resources in another account or region get no edge. Marmot records an edge once both ends are catalogued, so a function whose source was catalogued after it gets its edge on its next run. Kafka topics are named as the Kafka plugin names them: for a self-managed cluster with its first bootstrap server as a host hint, which Marmot resolves to the zone of the Kafka pipeline reading that server, and for Amazon MSK with no zone, since the event source names the cluster by ARN only.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
