The Elasticsearch plugin catalogues indices, data streams and aliases, reading each index's mapping for its fields.

## Required permissions

The connecting user needs the `monitor` cluster privilege and `view_index_metadata` on the indices to discover. The built-in `viewer` role is usually enough.
