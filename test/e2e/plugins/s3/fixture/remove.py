# Removes the e2e-logs bucket for the removal step. Moto writes access logs from e2e-landing into it, so it is emptied first, as AWS also requires.
import boto3

s3 = boto3.client("s3", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
for obj in s3.list_objects_v2(Bucket="e2e-logs").get("Contents", []):
    s3.delete_object(Bucket="e2e-logs", Key=obj["Key"])
s3.delete_bucket(Bucket="e2e-logs")
