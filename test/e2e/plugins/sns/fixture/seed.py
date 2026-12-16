# Seeds the SNS fixture into the Moto server in this container: a tagged topic with a display name and two subscriptions, a plain topic and a FIFO topic. Run inside the moto container as: python - < seed.py
import boto3

kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sns = boto3.client("sns", **kw)
sqs = boto3.client("sqs", **kw)

orders = sns.create_topic(Name="e2e-order-events", Attributes={"DisplayName": "Order events"}, Tags=[{"Key": "team", "Value": "payments"}])["TopicArn"]
sns.create_topic(Name="e2e-alerts")
sns.create_topic(Name="e2e-ledger.fifo", Attributes={"FifoTopic": "true"})

queue = sqs.create_queue(QueueName="e2e-order-events-sub")["QueueUrl"]
queue_arn = sqs.get_queue_attributes(QueueUrl=queue, AttributeNames=["QueueArn"])["Attributes"]["QueueArn"]
sns.subscribe(TopicArn=orders, Protocol="sqs", Endpoint=queue_arn)
sns.subscribe(TopicArn=orders, Protocol="email", Endpoint="e2e@example.com")
