# Seeds the Lambda fixture into the Moto server in this container: an IAM role, a VPC with two subnets and a security group, a layer, a fully configured Python function and a plain Node.js one, and the event sources and destinations the functions' lineage comes from: an SQS queue, a Kinesis stream and a DynamoDB table's stream feeding them, an SNS topic for successes and an SQS queue for failures. Moto stores the code but never runs it. Run inside the moto container as: python - < seed.py
import io
import json
import zipfile

import boto3

kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
iam = boto3.client("iam", **kw)
ec2 = boto3.client("ec2", **kw)
lam = boto3.client("lambda", **kw)
sqs = boto3.client("sqs", **kw)
sns = boto3.client("sns", **kw)
kinesis = boto3.client("kinesis", **kw)
ddb = boto3.client("dynamodb", **kw)


def code(name, body):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        info = zipfile.ZipInfo(name, date_time=(2026, 1, 1, 0, 0, 0))
        z.writestr(info, body)
    return buf.getvalue()


role = iam.create_role(
    RoleName="e2e-lambda",
    AssumeRolePolicyDocument=json.dumps({"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}),
)["Role"]["Arn"]

vpc = ec2.create_vpc(CidrBlock="10.20.0.0/16")["Vpc"]["VpcId"]
subnets = [ec2.create_subnet(VpcId=vpc, CidrBlock=f"10.20.{i}.0/24")["Subnet"]["SubnetId"] for i in (1, 2)]
sg = ec2.create_security_group(GroupName="e2e-lambda", Description="e2e", VpcId=vpc)["GroupId"]

layer = lam.publish_layer_version(LayerName="e2e-common", Content={"ZipFile": code("python/common.py", "X = 1\n")}, CompatibleRuntimes=["python3.12"])["LayerVersionArn"]

lam.create_function(
    FunctionName="e2e-enrich-orders",
    Runtime="python3.12",
    Role=role,
    Handler="app.handler",
    Code={"ZipFile": code("app.py", "def handler(event, context):\n    return event\n")},
    Description="Enriches orders",
    Timeout=30,
    MemorySize=512,
    Architectures=["arm64"],
    Environment={"Variables": {"STAGE": "e2e", "API_TOKEN": "not-a-secret"}},
    VpcConfig={"SubnetIds": subnets, "SecurityGroupIds": [sg]},
    TracingConfig={"Mode": "Active"},
    EphemeralStorage={"Size": 1024},
    Layers=[layer],
    Tags={"team": "payments"},
)
lam.create_function(
    FunctionName="e2e-notify",
    Runtime="nodejs20.x",
    Role=role,
    Handler="index.handler",
    Code={"ZipFile": code("index.js", "exports.handler = async () => 1;\n")},
)


def queue_arn(name):
    url = sqs.create_queue(QueueName=name)["QueueUrl"]
    return sqs.get_queue_attributes(QueueUrl=url, AttributeNames=["QueueArn"])["Attributes"]["QueueArn"]


orders_in = queue_arn("e2e-orders-in")
failures = queue_arn("e2e-enrich-failures")
events = sns.create_topic(Name="e2e-order-events")["TopicArn"]
kinesis.create_stream(StreamName="e2e-clicks", ShardCount=1)
clicks = kinesis.describe_stream(StreamName="e2e-clicks")["StreamDescription"]["StreamARN"]
table_stream = ddb.create_table(
    TableName="e2e-orders-table",
    KeySchema=[{"AttributeName": "id", "KeyType": "HASH"}],
    AttributeDefinitions=[{"AttributeName": "id", "AttributeType": "S"}],
    BillingMode="PAY_PER_REQUEST",
    StreamSpecification={"StreamEnabled": True, "StreamViewType": "NEW_IMAGE"},
)["TableDescription"]["LatestStreamArn"]

lam.create_event_source_mapping(FunctionName="e2e-enrich-orders", EventSourceArn=orders_in, BatchSize=10)
lam.create_event_source_mapping(
    FunctionName="e2e-notify", EventSourceArn=clicks, StartingPosition="LATEST",
    DestinationConfig={"OnFailure": {"Destination": failures}},
)
lam.create_event_source_mapping(FunctionName="e2e-notify", EventSourceArn=table_stream, StartingPosition="LATEST")
lam.put_function_event_invoke_config(
    FunctionName="e2e-enrich-orders",
    DestinationConfig={"OnSuccess": {"Destination": events}, "OnFailure": {"Destination": failures}},
)
