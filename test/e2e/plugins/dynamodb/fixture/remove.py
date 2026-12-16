# Removes the e2e-sessions table for the removal step.
import boto3

ddb = boto3.client("dynamodb", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
ddb.delete_table(TableName="e2e-sessions")
