The MongoDB plugin catalogues databases and collections, inferring each collection's schema from a sample of its documents and recording its indexes.

Databases carry no `created` time, because MongoDB does not record when a database was created. Earlier versions put the time of the scan there, which rewrote every database on every run.

Sizes of databases and collections are recorded as the `asset.size_bytes` statistic, and the asset's page shows the last one. They are not metadata, because they move between runs.

## Schema sampling and indexes

With `sample_schema` on (the default), each collection's columns are inferred from up to `sample_size` documents (1000 by default, `-1` for the whole collection), drawn at random with `$sample` while `use_random_sampling` is on and in natural order otherwise. Each column has `column_name` (a dotted path for a field inside a nested document), `data_type` (MongoDB's type alias such as `string`, `int` or `object`, several joined by `|` when the sample holds more than one) and `is_nullable` (true when some sampled document lacks the field or holds null), with `_id` marked as the primary key. Views are not sampled. Sampling one collection stops after 30 seconds, which matters most with `sample_size: -1` on a large collection: the columns of the documents read by then are kept, the run log says sampling was cut short and the collection gets `schema_sample_incomplete: true`. At most `max_columns` columns are kept per collection (500 by default), the first ones in name order, so a collection used as a map with arbitrary keys stays readable; when a sample holds more, the collection gets `schema_truncated: true` and `schema_field_count`, the number of fields the sample held.

With `include_indexes` on (the default), the collection's indexes are recorded under `indexes` in its schema, each with `name`, `fields` (such as `sku:1` or `name:1,score:-1`, and `body:text,title:text` for a text index, named from its weights) and, where they apply, `unique`, `sparse`, `ttl` in seconds (0 expires each document at the date in its field) and `partial_filter`.

## Required permissions

The user needs read access to the databases to discover:

```javascript
db.createUser({
  user: "marmot_reader",
  pwd: "your-password",
  roles: [{ role: "read", db: "your_database" }]
})
```

To discover every database, grant `readAnyDatabase` instead.
