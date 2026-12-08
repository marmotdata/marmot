# Seeds the SQS fixture into the Moto server in this container: a standard queue with a dead letter queue, the dead letter queue itself and a FIFO queue. Run inside the moto container as: python - < seed.py
import json

import boto3

sqs = boto3.client("sqs", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")

dlq = sqs.create_queue(QueueName="e2e-orders-dlq", Attributes={"MessageRetentionPeriod": "1209600"}, tags={"team": "payments"})["QueueUrl"]
dlq_arn = sqs.get_queue_attributes(QueueUrl=dlq, AttributeNames=["QueueArn"])["Attributes"]["QueueArn"]
sqs.create_queue(
    QueueName="e2e-orders",
    Attributes={
        "VisibilityTimeout": "45",
        "DelaySeconds": "5",
        "ReceiveMessageWaitTimeSeconds": "10",
        "MaximumMessageSize": "65536",
        "RedrivePolicy": json.dumps({"deadLetterTargetArn": dlq_arn, "maxReceiveCount": "3"}),
    },
    tags={"team": "payments", "env": "e2e"},
)
sqs.create_queue(QueueName="e2e-ledger.fifo", Attributes={"FifoQueue": "true", "ContentBasedDeduplication": "true"})
