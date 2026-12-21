# Seeds the SNS fixture into the Moto server in this container: a tagged topic with a display name and three subscriptions (an SQS queue, a Lambda function and an email address), a plain topic and a FIFO topic. Run inside the moto container as: python - < seed.py
import io
import json
import zipfile

import boto3

kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sns = boto3.client("sns", **kw)
sqs = boto3.client("sqs", **kw)
iam = boto3.client("iam", **kw)
lam = boto3.client("lambda", **kw)

orders = sns.create_topic(Name="e2e-order-events", Attributes={"DisplayName": "Order events"}, Tags=[{"Key": "team", "Value": "payments"}])["TopicArn"]
sns.create_topic(Name="e2e-alerts")
sns.create_topic(Name="e2e-ledger.fifo", Attributes={"FifoTopic": "true"})

queue = sqs.create_queue(QueueName="e2e-order-events-sub")["QueueUrl"]
queue_arn = sqs.get_queue_attributes(QueueUrl=queue, AttributeNames=["QueueArn"])["Attributes"]["QueueArn"]
sns.subscribe(TopicArn=orders, Protocol="sqs", Endpoint=queue_arn)
sns.subscribe(TopicArn=orders, Protocol="email", Endpoint="e2e@example.com")

buf = io.BytesIO()
with zipfile.ZipFile(buf, "w") as z:
    z.writestr(zipfile.ZipInfo("index.js", date_time=(2026, 1, 1, 0, 0, 0)), "exports.handler = async () => 1;\n")
role = iam.create_role(
    RoleName="e2e-sns-lambda",
    AssumeRolePolicyDocument=json.dumps({"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}),
)["Role"]["Arn"]
handler = lam.create_function(FunctionName="e2e-order-handler", Runtime="nodejs20.x", Role=role, Handler="index.handler", Code={"ZipFile": buf.getvalue()})["FunctionArn"]
sns.subscribe(TopicArn=orders, Protocol="lambda", Endpoint=handler)
