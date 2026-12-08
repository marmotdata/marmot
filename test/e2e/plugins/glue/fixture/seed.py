# Seeds the Glue fixture into the Moto server in this container: two databases, a partitioned Parquet table with column comments, a plain table, an Iceberg table the plugin must skip, a Spark job, a Python shell job and a scheduled crawler. Run inside the moto container as: python - < seed.py
import boto3

glue = boto3.client("glue", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
role = "arn:aws:iam::123456789012:role/e2e-glue"

glue.create_database(DatabaseInput={"Name": "e2e_lake", "Description": "Raw landing zone", "LocationUri": "s3://e2e-lake/", "Parameters": {"owner": "data-eng"}})
glue.create_database(DatabaseInput={"Name": "e2e_marts"})

glue.create_table(DatabaseName="e2e_lake", TableInput={
    "Name": "orders",
    "Description": "Orders as they land",
    "Owner": "data-eng",
    "TableType": "EXTERNAL_TABLE",
    "Parameters": {"classification": "parquet"},
    "StorageDescriptor": {
        "Columns": [{"Name": "order_id", "Type": "bigint", "Comment": "Order key"}, {"Name": "amount", "Type": "decimal(10,2)"}],
        "Location": "s3://e2e-lake/orders/",
        "InputFormat": "org.apache.hadoop.hive.ql.io.parquet.MapredParquetInputFormat",
        "OutputFormat": "org.apache.hadoop.hive.ql.io.parquet.MapredParquetOutputFormat",
        "SerdeInfo": {"SerializationLibrary": "org.apache.hadoop.hive.ql.io.parquet.serde.ParquetHiveSerDe"},
    },
    "PartitionKeys": [{"Name": "dt", "Type": "string", "Comment": "Load date"}],
    "Retention": 30,
})
glue.create_table(DatabaseName="e2e_marts", TableInput={"Name": "daily_revenue", "StorageDescriptor": {"Columns": [{"Name": "day", "Type": "date"}, {"Name": "revenue", "Type": "double"}]}})
glue.create_table(DatabaseName="e2e_marts", TableInput={"Name": "customers_iceberg", "TableType": "EXTERNAL_TABLE", "Parameters": {"table_type": "ICEBERG"}, "StorageDescriptor": {"Columns": [{"Name": "id", "Type": "bigint"}]}})

glue.create_job(
    Name="e2e-load-orders",
    Description="Loads orders into the lake",
    Role=role,
    Command={"Name": "glueetl", "ScriptLocation": "s3://e2e-scripts/load_orders.py", "PythonVersion": "3"},
    GlueVersion="4.0",
    WorkerType="G.1X",
    NumberOfWorkers=4,
    Timeout=60,
    MaxRetries=2,
    Connections={"Connections": ["e2e-warehouse"]},
)
glue.create_job(Name="e2e-cleanup", Role=role, Command={"Name": "pythonshell", "ScriptLocation": "s3://e2e-scripts/cleanup.py"}, MaxCapacity=0.0625)

glue.create_crawler(
    Name="e2e-lake-crawler",
    Role=role,
    DatabaseName="e2e_lake",
    Description="Crawls the landing bucket",
    Targets={"S3Targets": [{"Path": "s3://e2e-lake/orders/"}, {"Path": "s3://e2e-lake/returns/"}]},
    Schedule="cron(0 3 * * ? *)",
    SchemaChangePolicy={"UpdateBehavior": "UPDATE_IN_DATABASE", "DeleteBehavior": "LOG"},
    RecrawlPolicy={"RecrawlBehavior": "CRAWL_EVERYTHING"},
)
