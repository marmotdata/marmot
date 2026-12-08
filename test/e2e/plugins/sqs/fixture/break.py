# Breaks the fixture for the proof that the test can fail: drops the redrive policy, so the DLQ edge and the redrive_policy field go.
import boto3

sqs = boto3.client("sqs", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sqs.set_queue_attributes(QueueUrl=sqs.get_queue_url(QueueName="e2e-orders")["QueueUrl"], Attributes={"RedrivePolicy": ""})
