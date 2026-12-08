# Breaks the fixture for the proof that the test can fail: points the direct-put stream at another bucket prefix. Run as: python - <prefix> < break.py
import sys

import boto3

p = sys.argv[1]
fh = boto3.client("firehose", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
d = fh.describe_delivery_stream(DeliveryStreamName=f"{p}-events-raw")["DeliveryStreamDescription"]
fh.update_destination(DeliveryStreamName=f"{p}-events-raw", CurrentDeliveryStreamVersionId=d["VersionId"], DestinationId=d["Destinations"][0]["DestinationId"], S3DestinationUpdate={"Prefix": "moved/"})
