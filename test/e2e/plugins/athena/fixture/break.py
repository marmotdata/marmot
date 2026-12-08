# Breaks the fixture for the proof that the test can fail: renames a column of e2e_lake.orders. Run as: python - <prefix> < break.py
import boto3

glue = boto3.client("glue", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
t = glue.get_table(DatabaseName="e2e_lake", Name="orders")["Table"]
sd = t["StorageDescriptor"]
sd["Columns"][1]["Name"] = "total"
glue.update_table(DatabaseName="e2e_lake", TableInput={"Name": "orders", "Description": t["Description"], "TableType": t["TableType"], "Parameters": t["Parameters"], "StorageDescriptor": sd, "PartitionKeys": t["PartitionKeys"]})
