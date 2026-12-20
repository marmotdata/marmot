# Seeds the Step Functions fixture into the Moto server in this container: the function, queue, topic and table the order workflow uses (catalogued by the lambda, sqs, sns and dynamodb plugins), two state machines, an activity, three EventBridge rules on two buses and two EventBridge Scheduler schedules. Moto stores the definitions but never runs them. Run inside the moto container as: python - < seed.py
import io
import json
import zipfile

import boto3

ACCOUNT = "123456789012"
kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
iam = boto3.client("iam", **kw)
lam = boto3.client("lambda", **kw)
sqs = boto3.client("sqs", **kw)
sns = boto3.client("sns", **kw)
ddb = boto3.client("dynamodb", **kw)
sfn = boto3.client("stepfunctions", **kw)
events = boto3.client("events", **kw)
scheduler = boto3.client("scheduler", **kw)


def trust(service):
    return json.dumps({"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": service}, "Action": "sts:AssumeRole"}]})


lambda_role = iam.create_role(RoleName="e2e-lambda", AssumeRolePolicyDocument=trust("lambda.amazonaws.com"))["Role"]["Arn"]
sfn_role = iam.create_role(RoleName="e2e-sfn", AssumeRolePolicyDocument=trust("states.amazonaws.com"))["Role"]["Arn"]
events_role = iam.create_role(RoleName="e2e-events", AssumeRolePolicyDocument=trust("events.amazonaws.com"))["Role"]["Arn"]

buf = io.BytesIO()
with zipfile.ZipFile(buf, "w") as z:
    z.writestr(zipfile.ZipInfo("app.py", date_time=(2026, 1, 1, 0, 0, 0)), "def handler(event, context):\n    return event\n")
fn = lam.create_function(FunctionName="e2e-enrich", Runtime="python3.12", Role=lambda_role, Handler="app.handler", Code={"ZipFile": buf.getvalue()})["FunctionArn"]

sqs.create_queue(QueueName="e2e-orders")
sns.create_topic(Name="e2e-alerts")
ddb.create_table(
    TableName="e2e-orders",
    KeySchema=[{"AttributeName": "id", "KeyType": "HASH"}],
    AttributeDefinitions=[{"AttributeName": "id", "AttributeType": "S"}],
    BillingMode="PAY_PER_REQUEST",
)

child = sfn.create_state_machine(
    name="e2e-child",
    type="EXPRESS",
    roleArn=sfn_role,
    definition=json.dumps({"QueryLanguage": "JSONata", "StartAt": "Pass", "States": {"Pass": {"Type": "Pass", "End": True}}}),
    loggingConfiguration={"level": "OFF", "includeExecutionData": False},
    tracingConfiguration={"enabled": False},
)["stateMachineArn"]

pipeline_definition = {
    "Comment": "Processes an order",
    "StartAt": "Enrich",
    "States": {
        "Enrich": {"Type": "Task", "Resource": "arn:aws:states:::lambda:invoke", "Parameters": {"FunctionName": "e2e-enrich", "Payload.$": "$"}, "Next": "Save"},
        "Save": {"Type": "Task", "Resource": "arn:aws:states:::dynamodb:putItem", "Parameters": {"TableName": "e2e-orders", "Item": {"id": {"S.$": "$.id"}}}, "Next": "Lookup"},
        "Lookup": {"Type": "Task", "Resource": "arn:aws:states:::dynamodb:getItem", "Parameters": {"TableName": "e2e-orders", "Key": {"id": {"S.$": "$.id"}}}, "Next": "Notify"},
        "Notify": {
            "Type": "Parallel",
            "Next": "Archive",
            "Branches": [
                {"StartAt": "Queue", "States": {"Queue": {"Type": "Task", "Resource": "arn:aws:states:::sqs:sendMessage", "Parameters": {"QueueUrl": f"https://sqs.us-east-1.amazonaws.com/{ACCOUNT}/e2e-orders", "MessageBody.$": "$"}, "End": True}}},
                {"StartAt": "Alert", "States": {"Alert": {"Type": "Task", "Resource": "arn:aws:states:::sns:publish", "Parameters": {"TopicArn": f"arn:aws:sns:us-east-1:{ACCOUNT}:e2e-alerts", "Message.$": "$"}, "End": True}}},
            ],
        },
        "Archive": {"Type": "Task", "Resource": "arn:aws:states:::aws-sdk:s3:putObject", "Parameters": {"Bucket": "e2e-archive", "Key.$": "$.id", "Body.$": "$"}, "Next": "Load"},
        "Load": {"Type": "Task", "Resource": "arn:aws:states:::glue:startJobRun.sync", "Parameters": {"JobName": "e2e-load"}, "Next": "Child"},
        "Child": {"Type": "Task", "Resource": "arn:aws:states:::states:startExecution.sync:2", "Parameters": {"StateMachineArn": child, "Input.$": "$"}, "Next": "Approve"},
        "Approve": {"Type": "Task", "Resource": f"arn:aws:states:us-east-1:{ACCOUNT}:activity:e2e-approve", "Next": "Batch"},
        "Batch": {"Type": "Task", "Resource": "arn:aws:states:::batch:submitJob.sync", "Parameters": {"JobName": "e2e", "JobQueue": "e2e-queue", "JobDefinition": "e2e-def"}, "Next": "Foreign"},
        "Foreign": {"Type": "Task", "Resource": "arn:aws:states:::lambda:invoke", "Parameters": {"FunctionName": "arn:aws:lambda:eu-west-1:999999999999:function:elsewhere"}, "Next": "Done"},
        "Done": {"Type": "Succeed"},
    },
}
pipeline = sfn.create_state_machine(
    name="e2e-order-pipeline",
    type="STANDARD",
    roleArn=sfn_role,
    definition=json.dumps(pipeline_definition),
    loggingConfiguration={"level": "ERROR", "includeExecutionData": False},
    tracingConfiguration={"enabled": True},
    tags=[{"key": "team", "value": "payments"}],
)["stateMachineArn"]

sfn.create_activity(name="e2e-approve", tags=[{"key": "owner", "value": "ops"}])

events.put_rule(Name="e2e-hourly", ScheduleExpression="rate(1 hour)", State="ENABLED", Description="Hourly order run", RoleArn=events_role, Tags=[{"Key": "team", "Value": "payments"}])
events.put_targets(Rule="e2e-hourly", Targets=[{"Id": "pipeline", "Arn": pipeline, "RoleArn": events_role}, {"Id": "enrich", "Arn": fn}])

events.create_event_bus(Name="e2e-orders")
events.put_rule(Name="e2e-on-order", EventBusName="e2e-orders", EventPattern=json.dumps({"source": ["e2e.orders"]}), State="DISABLED")
events.put_targets(Rule="e2e-on-order", EventBusName="e2e-orders", Targets=[{"Id": "child", "Arn": child, "RoleArn": events_role}])

# Starts neither a state machine nor a Lambda function, so it is not catalogued.
events.put_rule(Name="e2e-to-queue", ScheduleExpression="rate(1 day)", State="ENABLED")
events.put_targets(Rule="e2e-to-queue", Targets=[{"Id": "queue", "Arn": f"arn:aws:sqs:us-east-1:{ACCOUNT}:e2e-orders"}])

scheduler.create_schedule_group(Name="e2e-etl")
scheduler.create_schedule(
    Name="e2e-nightly",
    GroupName="e2e-etl",
    ScheduleExpression="cron(0 2 * * ? *)",
    ScheduleExpressionTimezone="Europe/London",
    FlexibleTimeWindow={"Mode": "FLEXIBLE", "MaximumWindowInMinutes": 15},
    Target={"Arn": pipeline, "RoleArn": events_role, "Input": "{}"},
    Description="Nightly order run",
    State="ENABLED",
)
scheduler.create_schedule(
    Name="e2e-ping",
    ScheduleExpression="rate(5 minutes)",
    ScheduleExpressionTimezone="UTC",
    FlexibleTimeWindow={"Mode": "OFF"},
    Target={"Arn": fn, "RoleArn": events_role},
    State="ENABLED",
)
