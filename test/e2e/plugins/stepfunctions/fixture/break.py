# Breaks the fixture for the proof that the test can fail: rewrites the comment of e2e-order-pipeline's definition.
import json

import boto3

sfn = boto3.client("stepfunctions", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
arn = "arn:aws:states:us-east-1:123456789012:stateMachine:e2e-order-pipeline"
definition = json.loads(sfn.describe_state_machine(stateMachineArn=arn)["definition"])
definition["Comment"] = "Broken on purpose"
sfn.update_state_machine(stateMachineArn=arn, definition=json.dumps(definition))
