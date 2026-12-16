# Seeds the Glue pipeline fixture into the Moto server in this container: two jobs, a crawler into a database, and a tagged workflow whose three triggers start the first job, run the second when the first succeeds and run the crawler when the second succeeds, plus a scheduled trigger outside any workflow. Bucket names start with the prefix given as the first argument, because buckets are catalogued without a zone. Run inside the moto container as: python - <prefix> < seed.py
import sys

import boto3

p = sys.argv[1]
kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
glue = boto3.client("glue", **kw)
s3 = boto3.client("s3", **kw)
role = "arn:aws:iam::123456789012:role/e2e-glue"

s3.create_bucket(Bucket=f"{p}-landing")
glue.create_database(DatabaseInput={"Name": "e2e_lake"})
glue.create_job(Name="e2e-extract", Role=role, Command={"Name": "glueetl", "ScriptLocation": "s3://e2e-scripts/extract.py"})
glue.create_job(Name="e2e-transform", Role=role, Command={"Name": "pythonshell", "ScriptLocation": "s3://e2e-scripts/transform.py"})
glue.create_crawler(Name="e2e-landing-crawler", Role=role, DatabaseName="e2e_lake", Targets={"S3Targets": [{"Path": f"s3://{p}-landing/orders/"}]})

glue.create_workflow(Name="e2e-nightly", Description="Nightly load", DefaultRunProperties={"stage": "e2e", "batch": "nightly"}, MaxConcurrentRuns=1, Tags={"team": "data"})
glue.create_trigger(Name="e2e-start", WorkflowName="e2e-nightly", Type="ON_DEMAND", Description="Starts the nightly load", Actions=[{"JobName": "e2e-extract"}])
glue.create_trigger(Name="e2e-after-extract", WorkflowName="e2e-nightly", Type="CONDITIONAL", StartOnCreation=True, Predicate={"Logical": "AND", "Conditions": [{"LogicalOperator": "EQUALS", "JobName": "e2e-extract", "State": "SUCCEEDED"}]}, Actions=[{"JobName": "e2e-transform"}])
glue.create_trigger(Name="e2e-after-transform", WorkflowName="e2e-nightly", Type="CONDITIONAL", StartOnCreation=True, Predicate={"Logical": "ANY", "Conditions": [{"LogicalOperator": "EQUALS", "JobName": "e2e-transform", "State": "SUCCEEDED"}]}, Actions=[{"CrawlerName": "e2e-landing-crawler"}])
glue.create_trigger(Name="e2e-hourly", Type="SCHEDULED", Schedule="cron(0 * * * ? *)", Actions=[{"JobName": "e2e-transform"}])
