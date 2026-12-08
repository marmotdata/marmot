# Removes the trigger that runs the crawler for the removal step. Run as: python - <prefix> < remove.py
import boto3

glue = boto3.client("glue", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
glue.delete_trigger(Name="e2e-after-transform")
