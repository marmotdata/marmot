---
title: Search backend
sidebar_label: Search backend
description: Use Elasticsearch for fuzzy search across every field of the catalog.
---

# Search backend

Marmot searches with PostgreSQL out of the box. Add Elasticsearch for fuzzy matching across every field of a record, including metadata, descriptions, documentation and schemas.

Elasticsearch doesn't search the text of the READMEs, issues, pull requests and Markdown files that plugins bring in. Without it, [free text](../queries.md) finds those too. A search that finds nothing says that documents were left out.

## Connect Elasticsearch

```yaml
search:
  elasticsearch:
    enabled: true
    addresses:
      - "http://localhost:9200"
    index: "marmot"
```

Or with environment variables:

```bash
MARMOT_SEARCH_ELASTICSEARCH_ENABLED=true
MARMOT_SEARCH_ELASTICSEARCH_ADDRESSES=http://localhost:9200
MARMOT_SEARCH_ELASTICSEARCH_INDEX=marmot
```

## Options

Each key has an environment variable: `MARMOT_` followed by the key in capitals with dots as underscores, such as `MARMOT_SEARCH_ELASTICSEARCH_ADDRESSES`.

| Key                                     | Description                                                    | Default         |
| --------------------------------------- | -------------------------------------------------------------- | --------------- |
| `search.elasticsearch.enabled`          | Enable Elasticsearch for text search                           | `false`         |
| `search.elasticsearch.addresses`        | List of Elasticsearch node URLs                                | -               |
| `search.elasticsearch.username`         | HTTP Basic Auth username                                       | -               |
| `search.elasticsearch.password`         | HTTP Basic Auth password                                       | -               |
| `search.elasticsearch.index`            | Name of the Elasticsearch index                                | `marmot`        |
| `search.elasticsearch.bulk_size`        | Number of documents per bulk indexing batch                    | `500`           |
| `search.elasticsearch.flush_interval`   | Interval between bulk flushes in milliseconds                  | `1000`          |
| `search.elasticsearch.reindex_on_start` | Run a full reindex from PostgreSQL to Elasticsearch on startup | `false`         |
| `search.elasticsearch.shards`           | Number of primary shards for the index                         | cluster default |
| `search.elasticsearch.replicas`         | Number of replicas for the index                               | cluster default |

## TLS

Connect to a cluster over TLS with a CA certificate, and optionally a client certificate:

```yaml
search:
  elasticsearch:
    enabled: true
    addresses:
      - "https://es.example.com:9200"
    tls:
      ca_cert_path: "/etc/ssl/certs/es-ca.pem"
      cert_path: "/etc/ssl/certs/es-client.pem"
      key_path: "/etc/ssl/private/es-client-key.pem"
```

| Key                                             | Description                                            | Default |
| ----------------------------------------------- | ------------------------------------------------------ | ------- |
| `search.elasticsearch.tls.ca_cert_path`         | Path to CA certificate for verifying the ES server     | -       |
| `search.elasticsearch.tls.cert_path`            | Path to client certificate for mutual TLS              | -       |
| `search.elasticsearch.tls.key_path`             | Path to client private key for mutual TLS              | -       |
| `search.elasticsearch.tls.min_version`          | Minimum TLS version (`1.2` or `1.3`)                   | `1.2`   |
| `search.elasticsearch.tls.insecure_skip_verify` | Skip server certificate verification; development only | `false` |

## If Elasticsearch is down

Marmot keeps a list of what changed and sends it by itself, usually within a minute of Elasticsearch answering again. The same happens when Elasticsearch answers but takes no changes, such as when its disk is almost full. The list is kept in PostgreSQL, so a restart of Marmot loses nothing. Text search returns an error while Elasticsearch doesn't answer.

If Elasticsearch isn't reachable when Marmot starts, Marmot searches with PostgreSQL. It switches to Elasticsearch by itself once Elasticsearch answers and the reindex is done.

## Shards and replicas

Marmot uses the cluster's shard and replica counts unless you set them for its index:

```yaml
search:
  elasticsearch:
    enabled: true
    addresses:
      - "http://localhost:9200"
    shards: 3
    replicas: 1
```

They only apply when Marmot creates the index. To change them later, delete the index, which Marmot makes and fills again within a few minutes, or use the Elasticsearch split and shrink APIs.

## Index existing data

Marmot fills the index by itself, about a minute after it starts, when you add Elasticsearch to an instance that already has data and after an upgrade that needs it. The log says when a reindex starts and ends. If a reindex fails, Marmot waits longer before each new attempt, up to an hour.

To run one yourself, open **Settings → System** and, under **Search index**, select **Reindex search**. To run one at every start, set `reindex_on_start` to `true`.

If you run several servers and upgrade them one after another, reindex once yourself when the last one is upgraded, because the earlier release can save entries without the new search fields.

## Next steps

- [Search and the query language](../queries.md): what people can search for.
- [Configuration reference](index.md): every other setting.
