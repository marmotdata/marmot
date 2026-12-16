# Removes the e2e-baseline model for the removal step. Run as: python - <prefix> < remove.py
import boto3

sm = boto3.client("sagemaker", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sm.delete_model(ModelName="e2e-baseline")
