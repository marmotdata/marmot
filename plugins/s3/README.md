The S3 plugin catalogues the Amazon S3 buckets of an AWS account, each with its region, versioning, encryption, public access block, notification, lifecycle, replication, website, logging, transfer acceleration and requester pays settings, and its tags. The bucket is the asset; objects and prefixes inside it are not catalogued.

## Required permissions

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "s3:ListAllMyBuckets",
        "s3:GetBucketLocation",
        "s3:GetBucketVersioning",
        "s3:GetEncryptionConfiguration",
        "s3:GetBucketPublicAccessBlock",
        "s3:GetBucketNotification",
        "s3:GetLifecycleConfiguration",
        "s3:GetReplicationConfiguration",
        "s3:GetBucketWebsite",
        "s3:GetBucketLogging",
        "s3:GetAccelerateConfiguration",
        "s3:GetBucketRequestPayment",
        "s3:GetBucketTagging"
      ],
      "Resource": "*"
    }
  ]
}
```

Only `s3:ListAllMyBuckets` and `s3:GetBucketLocation` are essential, and `s3:GetBucketTagging` is only used with `tags_to_metadata`. A denied call does not stop the run, but encryption, lifecycle, replication, website and logging then read as `disabled` rather than unknown, so grant the full policy for those to be trustworthy.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, holding the policy above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
