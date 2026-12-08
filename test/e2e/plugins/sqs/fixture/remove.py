# Removes the FIFO queue for the removal step.
import boto3

sqs = boto3.client("sqs", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sqs.delete_queue(QueueUrl=sqs.get_queue_url(QueueName="e2e-ledger.fifo")["QueueUrl"])
