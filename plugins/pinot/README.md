The Pinot plugin catalogues the tables of an Apache Pinot cluster through the controller REST API, with each table's schema (dimensions, metrics and date-time fields), settings, segment counts, row counts and sizes. Realtime tables are linked to the Kafka topic or Kinesis stream they consume.

Row counts and sample data run as SQL. They go through the controller's `/sql` proxy, or straight to a broker's `/query/sql` when `broker_url` is set.

## Required permissions

On a cluster with authentication enabled, a read-only user with access to these controller endpoints is enough:

```
GET  /health
GET  /version
GET  /tables
GET  /tables/{name}
GET  /tables/{name}/schema
GET  /tables/{name}/size
GET  /segments/{name}
GET  /schemas/{name}
POST /sql
```
