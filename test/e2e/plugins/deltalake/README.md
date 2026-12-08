# deltalake

No service. `fixture/tables/` holds two Delta tables as hand-written transaction logs that follow the Delta protocol (the plugin reads only `_delta_log`, so no Parquet data files are checked in):

- `orders`: three commits (create with two partitioned files, append, OPTIMIZE that removes two files and adds one), a description, table properties and a partition column.
- `customers`: one commit, no description or partitions, a reader/writer protocol of 2/5 and nested struct and array column types.

The test copies them into the stack's files directory (`MARMOT_E2E_FILES_DIR`, the only place Marmot lets plugins read) and points `table_paths` at both.

Removal: the plugin catalogues only the paths it is given, so the test drops `customers` from `table_paths` and asserts its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).

Break: `fixture/break/` adds a DELETE commit to `orders`, which changes its version, file count and size.

Limits: no checkpoint Parquet file is covered, and no S3 or git source.
