# Sends two messages to the dead letter queue for the dlq_not_empty trigger and the tools. Run inside the moto container as: python - < send.py
import boto3

sqs = boto3.client("sqs", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
dlq = sqs.get_queue_url(QueueName="e2e-orders-dlq")["QueueUrl"]
for body in ("order 1 failed", "order 2 failed"):
    sqs.send_message(QueueUrl=dlq, MessageBody=body)
