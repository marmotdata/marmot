The Delta Lake plugin reads the `_delta_log` transaction log of each table directory you list, on a local path, under an S3 prefix or in a Git repository, and catalogues the table with its schema, partition columns, current version, and the number and total size of its active data files. It starts from the latest checkpoint and replays the JSON commits after it.

From S3, only the `_delta_log` directory is downloaded, never the data files, so the credentials need `s3:ListBucket` and `s3:GetObject` on those prefixes. A Git source clones the whole repository.

## Limits

- A table is named after the last segment of its path, so two tables in directories of the same name land on one asset. Catalogue them in separate pipelines with different `zone` values to keep them apart.
- A path that cannot be read, or holds no valid log, is logged and skipped.
