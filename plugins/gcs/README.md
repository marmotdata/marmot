The GCS plugin catalogues the buckets in a Google Cloud project, with their location, storage class, encryption settings and lifecycle rules.

## Required permissions

Grant **Storage Bucket Viewer** (`roles/storage.bucketViewer`), or a custom role with `storage.buckets.list` and `storage.buckets.get`. Counting objects (`include_object_count`) also needs `storage.objects.list`, and can be slow on large buckets. An unreachable endpoint fails the run within 30 seconds, and a count that fails fails the run rather than writing buckets without it.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a service account key. Create a Workload Identity Federation provider that trusts your Marmot instance, then grant the role above to the pipeline's principal, or let it impersonate a service account that holds it. The form shows the steps with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
