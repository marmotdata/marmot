The Cloud Run plugin catalogues the services and jobs in a Google Cloud project through the Cloud Run Admin API v2. It records each workload's deployed image, scaling, networking and volumes, and each job's recent executions as run history.

Every region is scanned unless you name regions: the plugin asks for all of them in one call and, if Cloud Run refuses the `-` wildcard, lists the project's regions and reads each one. Regions Cloud Run reports as unreachable are logged and skipped rather than failing the run.

## Required permissions

Grant **Cloud Run Viewer** (`roles/run.viewer`) on the project, or a custom role with:

- `run.services.list`
- `run.jobs.list`
- `run.executions.list`
- `run.locations.list` (to list the regions when `locations` is empty)

## Sign in with Marmot's identity

Instead of a service account key, the pipeline can sign in through a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer. Grant the pipeline's subject, `pipeline:<name>`, the role above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate. The Connect step shows these steps with your pipeline's values filled in.

## Lineage

Cloud Run only reveals a data dependency through a volume mount. A Cloud Storage volume becomes a `FEEDS` edge from the bucket to the service or job that mounts it, matching the identity the GCS plugin gives that bucket.

Cloud SQL volumes are recorded in the `cloud_sql_instances` metadata field but produce no edge: the API does not say which engine an instance runs, so there is no provider to address it by.
