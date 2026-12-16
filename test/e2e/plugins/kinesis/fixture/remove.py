# Removes the e2e-audit stream for the removal step.
import boto3

kin = boto3.client("kinesis", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
kin.delete_stream(StreamName="e2e-audit")
