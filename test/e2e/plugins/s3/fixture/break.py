# Breaks the fixture for the proof that the test can fail: switches versioning on the landing bucket to Suspended and adds a bucket expected.json does not list.
import boto3

s3 = boto3.client("s3", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
s3.put_bucket_versioning(Bucket="e2e-landing", VersioningConfiguration={"Status": "Suspended"})
s3.create_bucket(Bucket="e2e-unexpected")
