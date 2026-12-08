# Seeds the Kinesis fixture into the Moto server in this container: a provisioned stream with two shards, one of them split, longer retention, KMS encryption, one enhanced monitoring metric (Moto keeps several in set order, which changes with the hash seed), a consumer and tags, and a plain on-demand stream. Run inside the moto container as: python - < seed.py
import boto3

kin = boto3.client("kinesis", endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")

kin.create_stream(StreamName="e2e-clicks", ShardCount=2, StreamModeDetails={"StreamMode": "PROVISIONED"})
kin.increase_stream_retention_period(StreamName="e2e-clicks", RetentionPeriodHours=48)
kin.start_stream_encryption(StreamName="e2e-clicks", EncryptionType="KMS", KeyId="alias/e2e-clicks")
kin.enable_enhanced_monitoring(StreamName="e2e-clicks", ShardLevelMetrics=["IncomingBytes"])
kin.add_tags_to_stream(StreamName="e2e-clicks", Tags={"team": "growth", "description": "Click events from the web shop"})
shard = kin.list_shards(StreamName="e2e-clicks")["Shards"][0]
start, end = int(shard["HashKeyRange"]["StartingHashKey"]), int(shard["HashKeyRange"]["EndingHashKey"])
kin.split_shard(StreamName="e2e-clicks", ShardToSplit=shard["ShardId"], NewStartingHashKey=str((start + end) // 2))
arn = kin.describe_stream_summary(StreamName="e2e-clicks")["StreamDescriptionSummary"]["StreamARN"]
kin.register_stream_consumer(StreamARN=arn, ConsumerName="e2e-sessioniser")

kin.create_stream(StreamName="e2e-audit", StreamModeDetails={"StreamMode": "ON_DEMAND"})
