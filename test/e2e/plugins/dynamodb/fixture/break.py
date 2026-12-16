# Breaks the fixture for the proof that the test can fail: adds a fourth item to e2e-orders, so item_count changes.
import boto3

ddb = boto3.client("dynamodb", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
ddb.put_item(TableName="e2e-orders", Item={"customer_id": {"S": "c3"}, "order_id": {"S": "o9"}, "status": {"S": "new"}, "placed_at": {"N": "1700000009"}})
