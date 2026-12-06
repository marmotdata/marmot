The Google Pub/Sub plugin catalogues the topics and subscriptions of a Google Cloud project. Each topic `FEEDS` its subscriptions, and a dead letter topic is linked from the subscription that uses it. BigQuery and Cloud Storage subscriptions `PRODUCES` the table or bucket they write to, and a topic that ingests from Amazon Kinesis is fed by that stream; those assets belong to the BigQuery, GCS and Kinesis plugins.

## Required permissions

Grant the service account `roles/pubsub.viewer`. Without it, schemas are skipped and discovery continues. With neither `credentials_file` nor `credentials_json` set, Application Default Credentials are used.

With `include_sample_messages` on, previews pull up to 20 messages from a pull subscription for 5 seconds, which also needs `roles/pubsub.subscriber` on it. Every message is nacked, so Pub/Sub redelivers it to the real consumer straight after.

With `emulator_host` set, the plugin talks plaintext gRPC to the Pub/Sub emulator with no credentials, and assets get no console links.

## Sign in with Marmot's identity

The pipeline can sign in without a service account key. Set `workload_identity_provider` to a Workload Identity Federation provider that trusts Marmot as an OIDC issuer, then grant the pipeline's subject the role above directly, or `roles/iam.workloadIdentityUser` on a service account named in `service_account`. The form shows the issuer, subject and audience with your pipeline's values filled in.
