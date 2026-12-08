# Breaks the fixture for the proof that the test can fail: changes the description tag of e2e-clicks.
import boto3

kin = boto3.client("kinesis", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
kin.add_tags_to_stream(StreamName="e2e-clicks", Tags={"description": "Something else"})
