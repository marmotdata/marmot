# Removes the direct-put S3 stream for the removal step. Run as: python - <prefix> < remove.py
import sys

import boto3

fh = boto3.client("firehose", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
fh.delete_delivery_stream(DeliveryStreamName=f"{sys.argv[1]}-events-raw")
