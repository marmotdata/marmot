The OpenSearch plugin catalogues the indices of an OpenSearch cluster with their field mappings as columns, along with data streams and aliases. Each data stream is linked to its backing indices with `CONTAINS` edges, and each alias to the indices it points at with `REFERENCES` edges. Indices whose name starts with `.` are system indices and are skipped unless `include_system_indices` is on.

It is tested against OpenSearch 1.3, 2.11 and 3.

## Required permissions

The connecting user needs `cluster_monitor` and `indices_monitor` permissions. The built-in `readall` role is usually sufficient.
