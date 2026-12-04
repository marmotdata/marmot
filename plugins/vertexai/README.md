The Vertex AI plugin discovers models, prediction endpoints, managed datasets, feature groups and pipeline jobs from a Google Cloud project.

Managed datasets and feature groups are both catalogued as Datasets, with a feature group's features as the schema. Pipeline jobs are catalogued as Jobs with run history.

Pipeline jobs are off by default because a project keeps a long job history. Turn them on with `include_pipeline_jobs: true`.

Vertex AI has no wildcard location and serves regional resources from the location's own host, so `locations` is required and each one is scanned through its own endpoint.

## Naming

Vertex AI display names are not unique. An asset is named after its display name, and when more than one resource of the same kind shares one, every one of them is named `display name (resource id)`. A feature group is named after its id.

## Lineage

| Edge | Meaning |
|------|---------|
| GCS bucket FEEDS model | The bucket holding the model artifact |
| Model FEEDS endpoint | The endpoint serves the model |
| Pipeline job PRODUCES model | The job the model was produced by |
| BigQuery table FEEDS dataset | The table a tabular or time series dataset reads |
| GCS bucket FEEDS dataset | The bucket a dataset reads its files or blobs from |
| BigQuery table FEEDS feature group | The table the feature group reads its features from |

Edges into BigQuery and Cloud Storage name assets those plugins own. Marmot drops an edge whose other end is not catalogued.

## Required Permissions

`roles/aiplatform.viewer` covers every call this plugin makes. With no credentials set, Application Default Credentials are used.

## Testing

Google publishes no Vertex AI emulator. The end to end tests serve the aiplatform API themselves, built from the generated API structs, and drive the plugin binary over the gRPC wire:

    MARMOT_TEST_VERTEXAI_ENDPOINT=http://127.0.0.1:18821 go test ./...

## Keyless authentication

Wherever the Marmot server has a workload identity issuer, the pipeline can sign in with Marmot's identity instead of a service account key. Choose **Marmot's identity** when adding the source: the form shows the issuer, subject and audience to trust, and the setup steps with them filled in. Set `workload_identity_provider` to a Workload Identity Federation provider that trusts your Marmot zone as an OIDC issuer, and grant the pipeline's subject, `pipeline:<name>` as reported by the pipeline API, the role above directly (`principal://iam.googleapis.com/<pool>/subject/pipeline:<name>`), or grant it `roles/iam.workloadIdentityUser` on a service account named in `service_account`. No key exists anywhere; Marmot mints a short-lived token for each run.

Set `zone` when you catalogue more than one project or region. It becomes part of every MRN the plugin owns, for example `mrn://asset/model/vertex-ai@prod/churn-predictor`. BigQuery tables are named `<project>.<dataset>.<table>` as the BigQuery plugin names them.
