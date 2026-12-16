The Firebase plugin catalogues a Firebase project's Firestore databases, with their collections and subcollections, and its Realtime Database instances.

Firestore stores no schema, so each collection's fields are inferred from a sample of its documents. A field missing from any sampled document, or null in one, is nullable; a field seen with two different types is `mixed`. A subcollection exists once per parent document, so its copies are catalogued as one asset with the document id left out of the name, for example `firestore/(default)/orders/lines`.

Cloud Storage for Firebase buckets are not discovered here: they are GCS buckets, which the GCS plugin catalogues.

## Required permissions

The identity needs read access to the project's Firestore databases and documents and its Realtime Database instances, for example `roles/datastore.viewer` and `roles/firebasedatabase.viewer`.

Any discovery failure fails the run, so Marmot withdraws nothing on a run that could not read the whole project: a database list, a collection, subcollection or document sample that cannot be read, a Firestore location the admin API reports unreachable, or a Realtime Database listing that fails. A project that uses only Firestore and whose identity lacks `firebasedatabase.instances.list` therefore fails every run until you set `include_realtime_database` to `false`. There is no switch to turn Firestore off.

Leaving `databases` empty lists every Firestore database through the admin API. The Firestore emulator does not implement that call, so name the databases when running against one.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a service account key. Create a Workload Identity Federation provider that trusts your Marmot instance, then grant the roles above to the pipeline's principal, or let it impersonate a service account that holds them. The form shows the steps with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
