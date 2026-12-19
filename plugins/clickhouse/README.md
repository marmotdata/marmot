The ClickHouse plugin reads databases, tables, views and their columns from ClickHouse's `system.databases`, `system.tables` and `system.columns`, with each table's row count and storage size. Tables are named `database.table`.

## Required permissions

The user needs read access to the system tables:

```sql
GRANT SELECT ON system.databases TO marmot_user;
GRANT SELECT ON system.tables TO marmot_user;
GRANT SELECT ON system.columns TO marmot_user;
```

For read-only discovery of every database:

```sql
GRANT SHOW DATABASES ON *.* TO marmot_user;
GRANT SHOW TABLES ON *.* TO marmot_user;
GRANT SHOW COLUMNS ON *.* TO marmot_user;
```

## Client certificates

The plugin can sign in with a client certificate instead of a password, over HTTPS or native TLS. ClickHouse takes the user from the certificate's common name, so create a user whose `ssl_certificates` common name matches it and leave `password` empty:

```sql
CREATE USER marmot_reader IDENTIFIED WITH ssl_certificate CN 'marmot_reader' SETTINGS PROFILE 'readonly';
GRANT SELECT ON your_database.* TO marmot_reader;
```

For a server that only serves HTTPS on 8443:

```yaml
host: clickhouse.internal
protocol: http
port: 8443
secure: true
user: marmot_reader
ca_file: /etc/marmot/clickhouse/ca.crt
cert_file: /etc/marmot/clickhouse/tls.crt
key_file: /etc/marmot/clickhouse/tls.key
server_name: clickhouse.internal
```

The server must ask for client certificates and trust the CA that signed them, through `caConfig` and a `verificationMode` of `relaxed` or `strict` under `openSSL.server` in its config.

`secure` is on unless the config sets `secure: false`, so a server that only speaks plaintext needs that opt-out. `protocol` is `native` by default; without a `port` it connects to 9440 (native TLS) while `secure` is on and to 9000 when it is off. With `http` the port defaults to 8443 when `secure` is on and 8123 when it is off. An explicit `port` is always used as given. `ca_file` is only needed when the server's certificate is not signed by a CA the machine already trusts, and `server_name` only when the name on that certificate is not `host`.

The certificate and key are read from disk for every new connection, so a certificate that cert-manager or another tool renews in place is picked up without restarting Marmot. When Marmot runs the plugin itself rather than a runner, `ca_file`, `cert_file` and `key_file` must sit under a path an admin added to `plugins.allowed_file_paths`, or Marmot refuses the pipeline.

## Data queries

Marmot can run read-only SQL against this source. Anything other than `SELECT` or `WITH` is refused before it reaches ClickHouse, and so is a statement that calls a table function reading from outside ClickHouse (`url`, `s3`, `file`, `remote`, `remoteSecure`, `cluster`, `mysql`, `postgresql`, `odbc`, `jdbc`, `hdfs`, `azureBlobStorage` or `input`). Every statement runs with the `readonly` setting, which ClickHouse enforces server-side, and one statement per call. A user whose profile is already read-only keeps its own `readonly` level, and with `readonly` set to 1 ClickHouse also refuses the per-query time and row limits Marmot sends, so that profile's own limits apply instead.

Each statement is planned with `EXPLAIN PLAN`, and every MergeTree table it reads is matched to the asset discovery gives that table; views are expanded into the tables behind them. A read the plan cannot name, such as a non-MergeTree engine or a `dictGet` call, needs a grant on the whole source.

The connecting user's own grants are the real boundary on what a query can read. Use a dedicated user with the `readonly` settings profile and `SELECT` only on the databases it should query:

```sql
CREATE USER marmot_reader IDENTIFIED WITH plaintext_password BY 'your-password' SETTINGS PROFILE 'readonly';
GRANT SELECT ON your_database.* TO marmot_reader;
```
