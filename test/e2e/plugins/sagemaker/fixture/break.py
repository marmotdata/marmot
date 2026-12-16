# Breaks the fixture for the proof that the test can fail: approves the pending registry version, so the latest approval status changes. Run as: python - <prefix> < break.py
import boto3

sm = boto3.client("sagemaker", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
for pkg in sm.list_model_packages(ModelPackageGroupName="e2e-churn-registry")["ModelPackageSummaryList"]:
    if pkg["ModelApprovalStatus"] != "Approved":
        sm.update_model_package(ModelPackageArn=pkg["ModelPackageArn"], ModelApprovalStatus="Approved")
