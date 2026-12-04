The Google Pub/Sub plugin discovers topics and subscriptions from a Google Cloud project, along with the links between them and the systems a subscription exports to.

Topics carry their labels, message storage policy, retention and schema. Subscriptions carry their delivery type (pull, push, BigQuery or Cloud Storage), acknowledgement settings, filter and dead letter policy.

## Authentication

With neither `credentials_file` nor `credentials_json` set, Application Default Credentials are used. The service account needs `roles/pubsub.viewer`; without it, schemas are skipped and discovery continues.

## Emulator

Set `emulator_host` to a `host:port` address to run against the Pub/Sub emulator. The connection then uses plaintext gRPC with no credentials, and assets get no Google Cloud console links.

## Sample Messages

With `include_sample_messages: true`, asset previews read up to 20 messages from a pull subscription for 5 seconds. Every message is nacked, so Pub/Sub redelivers it to the real consumer straight after.

## Keyless authentication

Wherever the Marmot server has a workload identity issuer, the pipeline can sign in with Marmot's identity instead of a service account key. Choose **Marmot's identity** when adding the source: the form shows the issuer, subject and audience to trust, and the setup steps with them filled in. Set `workload_identity_provider` to a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer, and grant the pipeline's subject, `pipeline:<name>` as reported by the pipeline API, the role above directly (`principal://iam.googleapis.com/<pool>/subject/pipeline:<name>`), or grant it `roles/iam.workloadIdentityUser` on a service account named in `service_account`. No key exists anywhere; Marmot mints a short-lived token for each run.
