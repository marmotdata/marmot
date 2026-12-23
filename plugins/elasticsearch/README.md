The Elasticsearch plugin catalogues indices, data streams and aliases, reading each index's mapping for its fields.

Index sizes are recorded as the `asset.size_bytes` statistic while `include_index_stats` is on, the default, and the asset's page shows the last one. They are not metadata, because they move between runs even when nothing else has changed.

## Required permissions

The connecting user needs the `monitor` cluster privilege and `view_index_metadata` on the indices to discover. The built-in `viewer` role is usually enough.
