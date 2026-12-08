# Seeds the SageMaker fixture into the Moto server in this container: a training job, the model built from its artifact, a second model, an endpoint serving the first model and a model registry group with an approved and a pending version. No feature group: Moto 5.2.7 answers CreateFeatureGroup and ListFeatureGroups with a 500. Bucket names start with the prefix given as the first argument, because buckets are catalogued without a zone. Run inside the moto container as: python - <prefix> < seed.py
import sys

import boto3

p = sys.argv[1]
kw = dict(endpoint_url="http://127.0.0.1:5000", region_name="us-east-1", aws_access_key_id="e2e", aws_secret_access_key="e2e")
s3 = boto3.client("s3", **kw)
sm = boto3.client("sagemaker", **kw)
role = "arn:aws:iam::123456789012:role/e2e-sagemaker"
image = "123456789012.dkr.ecr.us-east-1.amazonaws.com/xgboost:1.7"

for b in ("training", "models"):
    s3.create_bucket(Bucket=f"{p}-{b}")

sm.create_training_job(
    TrainingJobName="e2e-churn-train",
    AlgorithmSpecification={"TrainingImage": image, "TrainingInputMode": "File"},
    RoleArn=role,
    HyperParameters={"max_depth": "5", "eta": "0.2"},
    InputDataConfig=[{"ChannelName": "train", "DataSource": {"S3DataSource": {"S3DataType": "S3Prefix", "S3Uri": f"s3://{p}-training/churn/train/"}}}],
    OutputDataConfig={"S3OutputPath": f"s3://{p}-models/churn/"},
    ResourceConfig={"InstanceType": "ml.m5.large", "InstanceCount": 1, "VolumeSizeInGB": 10},
    StoppingCondition={"MaxRuntimeInSeconds": 3600},
    Tags=[{"Key": "team", "Value": "ml"}],
)
artifact = sm.describe_training_job(TrainingJobName="e2e-churn-train")["ModelArtifacts"]["S3ModelArtifacts"]

sm.create_model(
    ModelName="e2e-churn-xgb",
    ExecutionRoleArn=role,
    PrimaryContainer={"Image": image, "ModelDataUrl": artifact, "Mode": "SingleModel", "Environment": {"STAGE": "e2e", "API_KEY": "not-a-secret"}},
    EnableNetworkIsolation=True,
    Tags=[{"Key": "team", "Value": "ml"}],
)
sm.create_model(ModelName="e2e-baseline", ExecutionRoleArn=role, PrimaryContainer={"Image": image})

sm.create_endpoint_config(
    EndpointConfigName="e2e-churn-config",
    ProductionVariants=[{"VariantName": "primary", "ModelName": "e2e-churn-xgb", "InstanceType": "ml.m5.large", "InitialInstanceCount": 2, "InitialVariantWeight": 1.0}],
    DataCaptureConfig={"EnableCapture": True, "InitialSamplingPercentage": 10, "DestinationS3Uri": f"s3://{p}-models/capture/", "CaptureOptions": [{"CaptureMode": "Input"}]},
)
sm.create_endpoint(EndpointName="e2e-churn", EndpointConfigName="e2e-churn-config")

sm.create_model_package_group(ModelPackageGroupName="e2e-churn-registry", ModelPackageGroupDescription="Churn model versions")
for status in ("Approved", "PendingManualApproval"):
    sm.create_model_package(
        ModelPackageGroupName="e2e-churn-registry",
        ModelApprovalStatus=status,
        Domain="MACHINE_LEARNING",
        Task="CLASSIFICATION",
        InferenceSpecification={"Containers": [{"Image": image, "ModelDataUrl": artifact}], "SupportedContentTypes": ["text/csv"], "SupportedResponseMIMETypes": ["text/csv"]},
    )
