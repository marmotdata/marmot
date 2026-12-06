The Bigtable plugin catalogues the instances in a Google Cloud project and the tables and column families in each. Each instance contains its tables. Tables are identified in their MRN by `<instance>.<table>`, because a table name is only unique within an instance. Set `zone` to tell apart two projects that use the same Bigtable instance id (a name you choose, not a cloud availability zone).

Bigtable declares column families but not the qualifiers under them, and every value is raw bytes. To find columns, the plugin reads a sample of rows per table and records the `family:qualifier` pairs it saw, how many sampled rows held each one, and whether the values looked like text, an 8 byte number, or binary.

## Required permissions

`roles/bigtable.reader` on the project covers listing instances and tables and reading the sample rows. If you turn off columns and row counts, `roles/bigtable.viewer` is enough.

## Sign in with Marmot's identity

Instead of a service account key, the pipeline can sign in through a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer. Grant the pipeline's subject, `pipeline:<name>`, the role above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate. The Connect step shows these steps with your pipeline's values filled in.

## Limits

- Row counts read the whole table, up to a limit, so they are off by default.
- The emulator connects without TLS or credentials and cannot list its own instances, so name the instances alongside it. The plugin never reads `BIGTABLE_EMULATOR_HOST`, so one pipeline cannot change how another one connects.
