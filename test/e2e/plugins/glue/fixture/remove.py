# Removes the daily_revenue table, the only one e2e_marts gave, for the emptied step.
import boto3

glue = boto3.client("glue", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
glue.delete_table(DatabaseName="e2e_marts", Name="daily_revenue")
