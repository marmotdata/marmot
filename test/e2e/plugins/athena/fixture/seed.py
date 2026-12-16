# Seeds the Athena fixture into the Moto server in this container: a Glue database with a partitioned Parquet table and a Presto view over it, two buckets, a configured workgroup with one saved query beside Moto's primary workgroup. Bucket names start with the prefix given as the first argument, because buckets are catalogued without a zone. Run inside the moto container as: python - <prefix> < seed.py
import base64
import json
import sys

import boto3

p = sys.argv[1]
kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
s3 = boto3.client("s3", **kw)
glue = boto3.client("glue", **kw)
athena = boto3.client("athena", **kw)

s3.create_bucket(Bucket=f"{p}-lake")
s3.create_bucket(Bucket=f"{p}-results")

glue.create_database(DatabaseInput={"Name": "e2e_lake", "Description": "Raw landing zone", "LocationUri": f"s3://{p}-lake/", "Parameters": {"owner": "data-eng"}})
glue.create_table(DatabaseName="e2e_lake", TableInput={
    "Name": "orders",
    "Description": "Orders as they land",
    "TableType": "EXTERNAL_TABLE",
    "Parameters": {"classification": "parquet", "projection.enabled": "true"},
    "StorageDescriptor": {
        "Columns": [{"Name": "order_id", "Type": "bigint", "Comment": "Order key"}, {"Name": "amount", "Type": "double"}],
        "Location": f"s3://{p}-lake/orders/",
        "InputFormat": "org.apache.hadoop.hive.ql.io.parquet.MapredParquetInputFormat",
        "OutputFormat": "org.apache.hadoop.hive.ql.io.parquet.MapredParquetOutputFormat",
        "SerdeInfo": {"SerializationLibrary": "org.apache.hadoop.hive.ql.io.parquet.serde.ParquetHiveSerDe"},
    },
    "PartitionKeys": [{"Name": "dt", "Type": "string"}],
})
view_sql = "SELECT order_id, amount FROM e2e_lake.orders WHERE amount > 100"
presto = base64.b64encode(json.dumps({"originalSql": view_sql, "catalog": "awsdatacatalog", "schema": "e2e_lake", "columns": [{"name": "order_id", "type": "bigint"}, {"name": "amount", "type": "double"}]}).encode()).decode()
glue.create_table(DatabaseName="e2e_lake", TableInput={
    "Name": "big_orders",
    "TableType": "VIRTUAL_VIEW",
    "Parameters": {"presto_view": "true", "comment": "Presto View"},
    "ViewOriginalText": f"/* Presto View: {presto} */",
    "ViewExpandedText": "/* Presto View */",
    "StorageDescriptor": {"Columns": [{"Name": "order_id", "Type": "bigint"}, {"Name": "amount", "Type": "double"}]},
})

athena.create_work_group(
    Name="e2e-analytics",
    Description="Analysts' workgroup",
    Configuration={
        "ResultConfiguration": {"OutputLocation": f"s3://{p}-results/athena/", "EncryptionConfiguration": {"EncryptionOption": "SSE_S3"}},
        "EnforceWorkGroupConfiguration": True,
        "PublishCloudWatchMetricsEnabled": True,
        "BytesScannedCutoffPerQuery": 10000000,
        "RequesterPaysEnabled": False,
        "EngineVersion": {"SelectedEngineVersion": "Athena engine version 3"},
    },
)
athena.create_named_query(Name="big orders today", Description="Orders over 100 today", Database="e2e_lake", QueryString="SELECT * FROM orders WHERE dt = '2026-01-01'", WorkGroup="e2e-analytics")
