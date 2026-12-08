# Seeds the Firehose fixture into the Moto server in this container: the Kinesis stream, S3 buckets and Glue table the delivery streams are wired to, a Kinesis-to-S3 stream with Parquet conversion through the Glue table, a direct-put stream to S3 and a direct-put stream to an HTTP endpoint. Every name starts with the prefix given as the first argument, because the S3, Kinesis and Glue assets are catalogued without a zone. Run inside the moto container as: python - <prefix> < seed.py
import sys

import boto3

p = sys.argv[1]
kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
s3 = boto3.client("s3", **kw)
kin = boto3.client("kinesis", **kw)
glue = boto3.client("glue", **kw)
fh = boto3.client("firehose", **kw)
role = "arn:aws:iam::123456789012:role/e2e-firehose"

s3.create_bucket(Bucket=f"{p}-lake")
s3.create_bucket(Bucket=f"{p}-raw")
kin.create_stream(StreamName=f"{p}-clicks", ShardCount=1)
clicks_arn = kin.describe_stream_summary(StreamName=f"{p}-clicks")["StreamDescriptionSummary"]["StreamARN"]
glue.create_database(DatabaseInput={"Name": f"{p}_shop"})
glue.create_table(DatabaseName=f"{p}_shop", TableInput={"Name": "clicks", "StorageDescriptor": {"Columns": [{"Name": "url", "Type": "string"}], "Location": f"s3://{p}-lake/clicks/"}})

fh.create_delivery_stream(
    DeliveryStreamName=f"{p}-clicks-to-lake",
    DeliveryStreamType="KinesisStreamAsSource",
    KinesisStreamSourceConfiguration={"KinesisStreamARN": clicks_arn, "RoleARN": role},
    ExtendedS3DestinationConfiguration={
        "RoleARN": role,
        "BucketARN": f"arn:aws:s3:::{p}-lake",
        "Prefix": "clicks/",
        "ErrorOutputPrefix": "errors/",
        "CompressionFormat": "UNCOMPRESSED",
        "BufferingHints": {"SizeInMBs": 64, "IntervalInSeconds": 300},
        "DataFormatConversionConfiguration": {
            "Enabled": True,
            "SchemaConfiguration": {"CatalogId": "123456789012", "DatabaseName": f"{p}_shop", "TableName": "clicks", "Region": "us-east-1", "RoleARN": role},
            "InputFormatConfiguration": {"Deserializer": {"OpenXJsonSerDe": {}}},
            "OutputFormatConfiguration": {"Serializer": {"ParquetSerDe": {}}},
        },
    },
    Tags=[{"Key": "team", "Value": "growth"}],
)
fh.create_delivery_stream(
    DeliveryStreamName=f"{p}-events-raw",
    DeliveryStreamType="DirectPut",
    S3DestinationConfiguration={"RoleARN": role, "BucketARN": f"arn:aws:s3:::{p}-raw", "Prefix": "events/", "CompressionFormat": "GZIP", "BufferingHints": {"SizeInMBs": 5, "IntervalInSeconds": 60}},
)
fh.create_delivery_stream(
    DeliveryStreamName=f"{p}-to-webhook",
    DeliveryStreamType="DirectPut",
    HttpEndpointDestinationConfiguration={
        "EndpointConfiguration": {"Url": "https://hooks.example.com/ingest", "Name": "hooks", "AccessKey": "not-a-real-key"},
        "S3Configuration": {"RoleARN": role, "BucketARN": f"arn:aws:s3:::{p}-raw"},
        "RoleARN": role,
    },
)
