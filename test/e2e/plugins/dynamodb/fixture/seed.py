# Seeds the DynamoDB fixture into the Moto server in this container: a provisioned table with a sort key, a GSI, an LSI, a stream, TTL, point-in-time recovery, deletion protection, three items and tags, and a plain on-demand table. Run inside the moto container as: python - < seed.py
import boto3

ddb = boto3.client("dynamodb", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")

ddb.create_table(
    TableName="e2e-orders",
    AttributeDefinitions=[
        {"AttributeName": "customer_id", "AttributeType": "S"},
        {"AttributeName": "order_id", "AttributeType": "S"},
        {"AttributeName": "status", "AttributeType": "S"},
        {"AttributeName": "placed_at", "AttributeType": "N"},
    ],
    KeySchema=[{"AttributeName": "customer_id", "KeyType": "HASH"}, {"AttributeName": "order_id", "KeyType": "RANGE"}],
    BillingMode="PROVISIONED",
    ProvisionedThroughput={"ReadCapacityUnits": 5, "WriteCapacityUnits": 2},
    GlobalSecondaryIndexes=[{
        "IndexName": "by-status",
        "KeySchema": [{"AttributeName": "status", "KeyType": "HASH"}],
        "Projection": {"ProjectionType": "ALL"},
        "ProvisionedThroughput": {"ReadCapacityUnits": 1, "WriteCapacityUnits": 1},
    }],
    LocalSecondaryIndexes=[{
        "IndexName": "by-placed-at",
        "KeySchema": [{"AttributeName": "customer_id", "KeyType": "HASH"}, {"AttributeName": "placed_at", "KeyType": "RANGE"}],
        "Projection": {"ProjectionType": "KEYS_ONLY"},
    }],
    StreamSpecification={"StreamEnabled": True, "StreamViewType": "NEW_AND_OLD_IMAGES"},
    DeletionProtectionEnabled=True,
    Tags=[{"Key": "team", "Value": "payments"}],
)
ddb.update_time_to_live(TableName="e2e-orders", TimeToLiveSpecification={"Enabled": True, "AttributeName": "expires_at"})
ddb.update_continuous_backups(TableName="e2e-orders", PointInTimeRecoverySpecification={"PointInTimeRecoveryEnabled": True})
for i, (cust, status) in enumerate([("c1", "new"), ("c1", "paid"), ("c2", "new")]):
    ddb.put_item(TableName="e2e-orders", Item={"customer_id": {"S": cust}, "order_id": {"S": f"o{i}"}, "status": {"S": status}, "placed_at": {"N": str(1700000000 + i)}})

ddb.create_table(
    TableName="e2e-sessions",
    AttributeDefinitions=[{"AttributeName": "session_id", "AttributeType": "S"}],
    KeySchema=[{"AttributeName": "session_id", "KeyType": "HASH"}],
    BillingMode="PAY_PER_REQUEST",
)
