# Removes the e2e-hourly rule for the removal step.
import boto3

events = boto3.client("events", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
events.remove_targets(Rule="e2e-hourly", Ids=["pipeline", "enrich"])
events.delete_rule(Name="e2e-hourly")
