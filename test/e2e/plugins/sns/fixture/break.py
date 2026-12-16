# Breaks the fixture for the proof that the test can fail: changes the display name of the order events topic.
import boto3

sns = boto3.client("sns", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sns.set_topic_attributes(TopicArn="arn:aws:sns:us-east-1:123456789012:e2e-order-events", AttributeName="DisplayName", AttributeValue="Renamed")
