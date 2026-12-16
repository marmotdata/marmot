# Removes the e2e-notify function for the removal step.
import boto3

lam = boto3.client("lambda", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
lam.delete_function(FunctionName="e2e-notify")
