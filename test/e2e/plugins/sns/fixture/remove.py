# Removes the e2e-alerts topic for the removal step.
import boto3

sns = boto3.client("sns", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sns.delete_topic(TopicArn="arn:aws:sns:us-east-1:123456789012:e2e-alerts")
