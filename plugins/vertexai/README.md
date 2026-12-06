The Vertex AI plugin catalogues the models, prediction endpoints, managed datasets, feature groups and, when turned on, pipeline jobs of a Google Cloud project. Managed datasets and feature groups are both catalogued as Datasets, with a feature group's features as the schema, and pipeline jobs as Jobs with run history.

Vertex AI has no wildcard location and serves regional resources from each location's own host, so `locations` is required and each one is scanned separately.

| Edge | Meaning |
|------|---------|
| GCS bucket FEEDS model | The bucket holding the model artifact |
| Model FEEDS endpoint | The endpoint serves the model |
| Pipeline job PRODUCES model | The job the model was produced by |
| BigQuery table FEEDS dataset | The table a tabular or time series dataset reads |
| GCS bucket FEEDS dataset | The bucket a dataset reads its files or blobs from |
| BigQuery table FEEDS feature group | The table the feature group reads its features from |

Tables and buckets belong to the BigQuery and GCS plugins, and BigQuery tables are named `<project>.<dataset>.<table>` as that plugin names them. Marmot drops an edge whose other end is not catalogued.

Vertex AI display names are not unique. An asset is named after its display name, and when more than one resource of the same kind shares one, each is named `display name (resource id)`. A feature group is named after its id. Set `zone` when you catalogue more than one project or region; it becomes part of every MRN the plugin owns, for example `mrn://asset/model/vertex-ai@prod/churn-predictor`.

## Required permissions

`roles/aiplatform.viewer` covers every call this plugin makes. With no credentials set, Application Default Credentials are used.

## Sign in with Marmot's identity

The pipeline can sign in without a service account key. Set `workload_identity_provider` to a Workload Identity Federation provider that trusts Marmot as an OIDC issuer, then grant the pipeline's subject the role above directly, or `roles/iam.workloadIdentityUser` on a service account named in `service_account`. The form shows the issuer, subject and audience with your pipeline's values filled in.
