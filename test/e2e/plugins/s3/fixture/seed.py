# Seeds the S3 fixture into the Moto server in this container: three buckets in two regions, one with every bucket setting the plugin reads switched on, one plain and one website bucket. Run inside the moto container as: python - < seed.py
import boto3

s3 = boto3.client("s3", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
sqs = boto3.client("sqs", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")

s3.create_bucket(Bucket="e2e-logs", ACL="log-delivery-write")
s3.create_bucket(Bucket="e2e-site", CreateBucketConfiguration={"LocationConstraint": "eu-west-1"})
s3.create_bucket(Bucket="e2e-landing")

s3.put_bucket_versioning(Bucket="e2e-site", VersioningConfiguration={"Status": "Enabled"})
s3.put_bucket_website(Bucket="e2e-site", WebsiteConfiguration={"IndexDocument": {"Suffix": "index.html"}})

s3.put_bucket_versioning(Bucket="e2e-landing", VersioningConfiguration={"Status": "Enabled"})
s3.put_bucket_encryption(Bucket="e2e-landing", ServerSideEncryptionConfiguration={"Rules": [{"ApplyServerSideEncryptionByDefault": {"SSEAlgorithm": "AES256"}}]})
s3.put_public_access_block(Bucket="e2e-landing", PublicAccessBlockConfiguration={"BlockPublicAcls": True, "IgnorePublicAcls": False, "BlockPublicPolicy": True, "RestrictPublicBuckets": False})
s3.put_bucket_lifecycle_configuration(Bucket="e2e-landing", LifecycleConfiguration={"Rules": [{"ID": "expire-tmp", "Status": "Enabled", "Filter": {"Prefix": "tmp/"}, "Expiration": {"Days": 7}}]})
s3.put_bucket_logging(Bucket="e2e-landing", BucketLoggingStatus={"LoggingEnabled": {"TargetBucket": "e2e-logs", "TargetPrefix": "landing/"}})
s3.put_bucket_accelerate_configuration(Bucket="e2e-landing", AccelerateConfiguration={"Status": "Enabled"})
s3.put_bucket_replication(Bucket="e2e-landing", ReplicationConfiguration={"Role": "arn:aws:iam::123456789012:role/e2e-replication", "Rules": [{"ID": "to-site", "Status": "Enabled", "Priority": 1, "Filter": {"Prefix": ""}, "DeleteMarkerReplication": {"Status": "Disabled"}, "Destination": {"Bucket": "arn:aws:s3:::e2e-site"}}]})
queue_arn = sqs.get_queue_attributes(QueueUrl=sqs.create_queue(QueueName="e2e-landing-events")["QueueUrl"], AttributeNames=["QueueArn"])["Attributes"]["QueueArn"]
s3.put_bucket_notification_configuration(Bucket="e2e-landing", NotificationConfiguration={"QueueConfigurations": [{"QueueArn": queue_arn, "Events": ["s3:ObjectCreated:*"]}]})
s3.put_bucket_tagging(Bucket="e2e-landing", Tagging={"TagSet": [{"Key": "team", "Value": "data"}, {"Key": "env", "Value": "e2e"}]})
s3.put_bucket_tagging(Bucket="e2e-logs", Tagging={"TagSet": [{"Key": "team", "Value": "platform"}]})
