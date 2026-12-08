# Breaks the fixture for the proof that the test can fail: changes the workflow's description and default run properties (Moto 5.2.7 has no UpdateTrigger). Run as: python - <prefix> < break.py
import boto3

glue = boto3.client("glue", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
glue.update_workflow(Name="e2e-nightly", Description="Changed", DefaultRunProperties={"stage": "prod"})
