The Step Functions plugin catalogues the AWS Step Functions state machines and activities in one region, and the EventBridge rules and EventBridge Scheduler schedules that start a state machine. Each state machine carries a summary of its definition: its start state, its state types and every resource its Task states call.

The plugin reads each definition, including Parallel branches and Map item processors, and links the state machine to the Lambda functions, Glue jobs, nested state machines and activities it runs, the queues, topics, tables, buckets and streams it writes to, and those it reads from. A rule or schedule depends on the state machine it starts. Direct ARNs, optimised integrations such as `arn:aws:states:::glue:startJobRun.sync`, AWS SDK integrations such as `arn:aws:states:::aws-sdk:s3:getObject` and Distributed Map item readers and result writers are understood. A parameter worked out at run time, such as `"FunctionName.$": "$.fn"` or a JSONata expression, names nothing to link to, and Batch, ECS and other services without a Marmot plugin only show in the task resources.

The read tools never return execution input or output, which can hold personal data.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "states:ListStateMachines",
        "states:DescribeStateMachine",
        "states:ListActivities",
        "states:ListTagsForResource",
        "events:ListEventBuses",
        "events:ListRules",
        "events:ListTargetsByRule",
        "events:ListTagsForResource",
        "scheduler:ListSchedules",
        "scheduler:GetSchedule"
      ],
      "Resource": "*"
    }
  ]
}
```

The tag reads are only needed with tags as metadata, and the EventBridge and Scheduler reads only while rules and schedules are on. A read that fails for one state machine, rule or schedule fails the run, so a denied read never empties what the catalog holds.

The tools need `states:DescribeExecution`, `states:ListExecutions` and `states:GetExecutionHistory` to read; `states:StartExecution`, `states:StopExecution` and `states:RedriveExecution` to change executions; `events:DescribeRule`, `events:EnableRule` and `events:DisableRule` for rules; and `scheduler:UpdateSchedule` with `iam:PassRole` on the schedule's role for schedules. The `execution_failed` trigger needs `states:ListStateMachines`, `states:ListExecutions` and `states:DescribeExecution`. Every write is written to the plugin's log with the task run, chat turn or MCP call and person behind it.

To sign in with Marmot's identity instead of access keys, register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in.

## Naming

State machines and activities are named by their name, for example `mrn://asset/statemachine/stepfunctions@<zone>/order-pipeline`. Rules are `<event-bus>.<rule>` and schedules `<group>.<schedule>`, under the provider `eventbridge`. Edges point at the MRNs the Lambda, Glue, SQS, SNS, DynamoDB, S3, Kinesis and Firehose plugins give their assets, a Lambda function without a version or alias, so give those plugins the same zone as this one. A zone is one account's region, so a resource in another account or region is left out of lineage.
