The Redis plugin catalogues the logical databases (db0 to db15) of a Redis server that hold keys, using the `INFO` command for server details and its Keyspace section to find them.

A database is identified in its MRN by its number alone (`db0`), because a Redis server has no name of its own. Set `zone` to a short name such as `sessions` for each server so that two servers do not share the same `db0` asset. The name is one you choose, not a cloud availability zone.

Each database records the server's version, replication role and eviction policy, and its key and expiring-key counts. Figures that change between runs while the data does not, such as uptime, connected clients, used memory and the average TTL, are not recorded.

## Required permissions

The connecting user needs permission to run `INFO`. All users can by default, but with Redis ACLs:

```
ACL SETUSER marmot_reader on >password ~* &* +info +ping +select
```
