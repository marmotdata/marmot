# Breaks the fixture for the proof that the test can fail: raises the memory of e2e-enrich-orders.
import boto3

lam = boto3.client("lambda", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
lam.update_function_configuration(FunctionName="e2e-enrich-orders", MemorySize=1024)
