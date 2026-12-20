The Step Functions plugin catalogues the AWS Step Functions state machines and activities in one region, and the EventBridge rules and EventBridge Scheduler schedules that start a state machine. Each state machine carries a summary of its definition. The summary gives the state it starts in, how many states and Task states it has, the state types and every resource its Task states call.

The plugin reads each definition and links the state machine to what its Task states use, including states inside Parallel branches and Map item processors:

- State machine DEPENDS_ON a Lambda function, Glue job, nested state machine or activity it runs.
- State machine PRODUCES a queue, topic, table, bucket or stream it writes to.
- Table, bucket, queue or stream FEEDS the state machine when it reads from one.
- Rule or schedule DEPENDS_ON the state machine it starts, and the Lambda function it invokes when Lambda targets are on.

It understands direct Lambda and activity ARNs, the optimised integrations such as `arn:aws:states:::lambda:invoke` and `arn:aws:states:::glue:startJobRun.sync`, the AWS SDK integrations such as `arn:aws:states:::aws-sdk:s3:getObject`, and Distributed Map item readers and result writers. A parameter worked out at run time, such as `"FunctionName.$": "$.fn"` or a JSONata expression, names nothing the plugin can link to. Batch, ECS and other services have no Marmot plugin, so a state that calls them only shows in the state machine's task resources.

## MRNs

| Asset | MRN |
|---|---|
| State machine | `mrn://asset/statemachine/stepfunctions@<zone>/<name>` |
| Activity | `mrn://asset/activity/stepfunctions@<zone>/<name>` |
| EventBridge rule | `mrn://asset/rule/eventbridge@<zone>/<event-bus>.<rule>` |
| EventBridge schedule | `mrn://asset/schedule/eventbridge@<zone>/<group>.<schedule>` |

Edges point at the MRNs the other AWS plugins give their assets:

| Service | MRN |
|---|---|
| Lambda | `mrn://asset/function/lambda@<zone>/<function>`, without a version or alias |
| Glue | `mrn://asset/job/glue@<zone>/<job>` |
| SQS | `mrn://asset/queue/sqs@<zone>/<queue>` |
| SNS | `mrn://asset/topic/sns@<zone>/<topic>` |
| DynamoDB | `mrn://asset/table/dynamodb@<zone>/<table>` |
| S3 | `mrn://asset/bucket/s3@<zone>/<bucket>` |
| Kinesis | `mrn://asset/stream/kinesis@<zone>/<stream>` |
| Firehose | `mrn://asset/deliverystream/firehose@<zone>/<stream>` |

Give those plugins the same zone as this one for the edges to land on their assets. A zone is one account's region, so a resource in another account or region is left out of lineage.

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

The tools need, for what they do: `states:DescribeExecution`, `states:ListExecutions` and `states:GetExecutionHistory` to read; `states:StartExecution`, `states:StopExecution` and `states:RedriveExecution` to change executions; `events:DescribeRule`, `events:EnableRule` and `events:DisableRule` for rules; and `scheduler:UpdateSchedule` with `iam:PassRole` on the schedule's role for schedules. The trigger needs `states:ListStateMachines`, `states:ListExecutions` and `states:DescribeExecution`.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.

## Rules and schedules

Rules are read from every event bus in the region, or only the buses you list. A rule or schedule is catalogued when one of its targets is a state machine. Turn on Lambda targets to also catalogue those that invoke a Lambda function. EventBridge Scheduler tags schedule groups rather than schedules, so schedules carry no tags. A schedule that starts a state machine through the universal target (`aws-sdk:sfn:startExecution`) is not recognised.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `describe_execution` | Read | Returns an execution's status, dates, error and cause, and the size of its input and output |
| `list_executions` | Read | Returns a state machine's most recent executions, optionally of one status |
| `get_execution_history` | Read | Returns an execution's most recent history events: states entered and left, tasks run and errors met |
| `start_execution` | Bounded, self-healing | Starts one execution of an active state machine with a JSON object of at most 32 KiB as input |
| `stop_execution` | Costly, irreversible | Stops a running execution, which ends as aborted |
| `redrive_execution` | Costly, irreversible | Restarts a failed, timed out or aborted standard execution from the step that did not succeed, when AWS allows it |
| `enable_rule` | Bounded, reversible | Enables a disabled rule that starts a state machine or Lambda function; undone by `disable_rule` |
| `disable_rule` | Bounded, reversible | Disables such a rule; undone by `enable_rule` |
| `enable_schedule` | Bounded, reversible | Enables a disabled schedule that starts a state machine or Lambda function; undone by `disable_schedule` |
| `disable_schedule` | Bounded, reversible | Disables such a schedule; undone by `enable_schedule` |

Writes act only on what the runner's tools settings name; with none, tools only read. List state machines by name or ARN, rules as `<bus>/<rule>` and schedules as `<group>/<schedule>`, or the name alone for the default bus or group:

```yaml
tools:
  state_machines: ["order-pipeline"]
  rules: ["default/hourly-orders"]
  schedules: ["etl/nightly"]
```

The reads never return execution input or output, which can hold personal data. Each write is planned first, and runs only while its target still looks as it did in the plan. An execution started without a name is named after the task run and its input, so it shows in the console. A standard workflow keeps execution names, so a retried start is refused rather than run twice. A stop records the person and task run behind it in the execution's cause. Rules managed by another AWS service are refused. Changing a schedule sends every other field back unchanged, because Scheduler replaces a schedule as a whole. Every write is also written to the plugin's log with the task run and person behind it.

## Triggers

`execution_failed` polls Step Functions, every five minutes by default, and fires once for each execution of a watched state machine that fails, times out or is aborted after the watch starts. A redriven execution that ends badly again fires again. The event names the state machine and execution, and carries the execution's error and cause as untrusted detail.

## Removal

A state machine, activity, rule or schedule that is deleted, or a rule or schedule that stops targeting a state machine, is withdrawn on the next run.
