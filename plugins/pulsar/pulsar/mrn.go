package pulsar

import (
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// dataset is one table, index, topic, collection, bucket or stream outside Pulsar that an IO connector reads or writes. Type, Provider and Path follow the naming of the Marmot plugin that catalogues the technology, so the edge reaches the asset it made. Host is the host:port the connector names, empty when it names none; Marmot resolves it to the zone that owns the address.
type dataset struct {
	Type     string
	Provider string
	Path     []string
	Host     string
}

// MRN names the dataset with its host as a zone hint when there is one.
func (d dataset) MRN() string {
	m := mrn.Asset(d.Type, d.Provider, d.Path...)
	if d.Host != "" {
		return m.WithHost(d.Host).String()
	}
	return m.String()
}

// connectorDatasets maps an IO connector's config to the datasets outside Pulsar it moves data between: what a source reads from, or what a sink writes to for the topics it reads. It is the only place those MRN forms live. The connector is recognised by its built-in archive name (builtin://jdbc-postgres) or its class name, and a connector it does not know, or whose config names no target, gives none.
func connectorDatasets(kind, archive, className string, configs map[string]any, topics []topicName) []dataset {
	cfg := connectorConfig(configs)
	sink, source := kind == componentSink, kind == componentSource
	switch connectorID(archive, className) {
	case "jdbc-postgres":
		if sink {
			return jdbcSinkTable(cfg, "PostgreSQL", "5432")
		}
	case "jdbc-mariadb":
		if sink {
			return jdbcSinkTable(cfg, "MariaDB", "3306")
		}
	case "jdbc-clickhouse":
		if sink {
			return jdbcSinkTable(cfg, "ClickHouse", "8123")
		}
	case "elastic_search":
		if sink {
			return elasticsearchIndexes(cfg, topics)
		}
	case "kafka":
		// The Kafka source reads one Kafka topic and the Kafka sink writes one.
		if topic := cfg.get("topic"); topic != "" {
			return []dataset{{Type: "Topic", Provider: "Kafka", Path: []string{topic}, Host: kafkaHost(cfg.get("bootstrapServers"))}}
		}
	case "mongo":
		db, collection := cfg.get("database"), cfg.get("collection")
		if db != "" && collection != "" {
			return []dataset{{Type: "Collection", Provider: "MongoDB", Path: []string{db, collection}, Host: mongoHost(cfg.get("mongoUri"))}}
		}
	case "cassandra":
		keyspace, table := cfg.get("keyspace"), cfg.get("columnFamily")
		if sink && keyspace != "" && table != "" {
			return []dataset{{Type: "Table", Provider: "Cassandra", Path: []string{keyspace, table}, Host: firstHost(cfg.get("roots"), "9042")}}
		}
	case "kinesis":
		if stream := cfg.get("awsKinesisStreamName"); stream != "" {
			return []dataset{{Type: "Stream", Provider: "Kinesis", Path: []string{stream}}}
		}
	case "cloud-storage":
		if sink {
			return cloudStorageBucket(cfg)
		}
	case "debezium-postgres":
		if source {
			return debeziumTables(cfg, "PostgreSQL", "5432", true)
		}
	case "debezium-mysql":
		if source {
			return debeziumTables(cfg, "MySQL", "3306", false)
		}
	case "debezium-mssql":
		if source {
			return debeziumTables(cfg, "SQL Server", "1433", true)
		}
	case "debezium-mongodb":
		if source {
			return debeziumCollections(cfg)
		}
	}
	return nil
}

// connectorClasses maps the class of each connector Marmot recognises to its built-in archive name.
var connectorClasses = map[string]string{
	"org.apache.pulsar.io.jdbc.PostgresJdbcAutoSchemaSink":           "jdbc-postgres",
	"org.apache.pulsar.io.jdbc.MariadbJdbcAutoSchemaSink":            "jdbc-mariadb",
	"org.apache.pulsar.io.jdbc.ClickHouseJdbcAutoSchemaSink":         "jdbc-clickhouse",
	"org.apache.pulsar.io.elasticsearch.ElasticSearchSink":           "elastic_search",
	"org.apache.pulsar.io.kafka.KafkaBytesSink":                      "kafka",
	"org.apache.pulsar.io.kafka.KafkaStringSink":                     "kafka",
	"org.apache.pulsar.io.kafka.KafkaBytesSource":                    "kafka",
	"org.apache.pulsar.io.kafka.KafkaStringSource":                   "kafka",
	"org.apache.pulsar.io.mongodb.MongoSink":                         "mongo",
	"org.apache.pulsar.io.mongodb.MongoSource":                       "mongo",
	"org.apache.pulsar.io.cassandra.CassandraStringSink":             "cassandra",
	"org.apache.pulsar.io.kinesis.KinesisSink":                       "kinesis",
	"org.apache.pulsar.io.kinesis.KinesisSource":                     "kinesis",
	"org.apache.pulsar.io.jcloud.sink.CloudStorageGenericRecordSink": "cloud-storage",
	"org.apache.pulsar.io.debezium.postgres.DebeziumPostgresSource":  "debezium-postgres",
	"org.apache.pulsar.io.debezium.mysql.DebeziumMysqlSource":        "debezium-mysql",
	"org.apache.pulsar.io.debezium.mssql.DebeziumMsSqlSource":        "debezium-mssql",
	"org.apache.pulsar.io.debezium.mongodb.DebeziumMongoDbSource":    "debezium-mongodb",
}

// connectorID names a connector by its built-in archive, else by its class.
func connectorID(archive, className string) string {
	if name, ok := strings.CutPrefix(strings.TrimSpace(archive), "builtin://"); ok && name != "" {
		switch {
		case strings.HasPrefix(name, "cloud-storage"):
			return "cloud-storage"
		case name == "elasticsearch":
			return "elastic_search"
		}
		return name
	}
	return connectorClasses[strings.TrimSpace(className)]
}

// connectorConfig reads string settings from a connector's configs.
type connectorConfig map[string]any

func (c connectorConfig) get(key string) string {
	switch v := c[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	}
	return ""
}

// list reads a comma-separated setting, trying each key in turn.
func (c connectorConfig) list(keys ...string) []string {
	for _, key := range keys {
		var out []string
		for _, part := range strings.Split(c.get(key), ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// jdbcSinkTable names the table a JDBC sink writes: tableName in the database of jdbcUrl, in the URL's currentSchema or public for PostgreSQL.
func jdbcSinkTable(cfg connectorConfig, provider, defaultPort string) []dataset {
	table := cfg.get("tableName")
	u, ok := parseJDBCURL(cfg.get("jdbcUrl"))
	if table == "" || !ok {
		return nil
	}
	db := strings.Trim(u.Path, "/")
	host := hostPort(u.Hostname(), u.Port(), defaultPort)
	parts := strings.Split(table, ".")
	if provider == "PostgreSQL" {
		if db == "" {
			return nil
		}
		schema := "public"
		if s := u.Query().Get("currentSchema"); s != "" {
			schema = s
		}
		if len(parts) == 2 {
			schema, table = parts[0], parts[1]
		}
		return []dataset{{Type: "Table", Provider: provider, Path: []string{db, schema, table}, Host: host}}
	}
	// In MariaDB and ClickHouse a qualifier is the database.
	if len(parts) == 2 {
		db, table = parts[0], parts[1]
	}
	if db == "" {
		if provider != "ClickHouse" {
			return nil
		}
		db = "default"
	}
	return []dataset{{Type: "Table", Provider: provider, Path: []string{db, table}, Host: host}}
}

// parseJDBCURL reads jdbc:<driver>://host:port/database?params.
func parseJDBCURL(raw string) (*url.URL, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "jdbc:")
	if !ok {
		return nil, false
	}
	u, err := url.Parse(rest)
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	return u, true
}

// elasticsearchIndexes names the index each topic is written to: indexName when set, else the topic's local name, which the sink uses then. Marmot's Elasticsearch plugin catalogues an index as a Table.
func elasticsearchIndexes(cfg connectorConfig, topics []topicName) []dataset {
	host := ""
	if urls := cfg.list("elasticSearchUrl"); len(urls) > 0 {
		host = urlHost(urls[0], "9200")
	}
	if index := cfg.get("indexName"); index != "" {
		return []dataset{{Type: "Table", Provider: "Elasticsearch", Path: []string{index}, Host: host}}
	}
	var out []dataset
	for _, t := range topics {
		out = append(out, dataset{Type: "Table", Provider: "Elasticsearch", Path: []string{strings.ToLower(t.Local)}, Host: host})
	}
	return out
}

// cloudStorageBucket names the bucket or container a cloud storage sink writes to.
func cloudStorageBucket(cfg connectorConfig) []dataset {
	bucket := cfg.get("bucket")
	if bucket == "" {
		return nil
	}
	switch strings.ToLower(cfg.get("provider")) {
	case "aws-s3", "s3v2":
		return []dataset{{Type: "Bucket", Provider: "S3", Path: []string{bucket}}}
	case "google-cloud-storage", "gcs":
		return []dataset{{Type: "Bucket", Provider: "GCS", Path: []string{bucket}}}
	case "azure-blob-storage":
		return []dataset{{Type: "Container", Provider: "AzureBlob", Path: []string{bucket}}}
	}
	return nil
}

// debeziumTables names each captured table. withSchema marks databases whose include list entries are schema.table inside database.dbname; otherwise an entry is database.table.
func debeziumTables(cfg connectorConfig, provider, defaultPort string, withSchema bool) []dataset {
	host := hostPort(cfg.get("database.hostname"), cfg.get("database.port"), defaultPort)
	db := cfg.get("database.dbname")
	if db == "" {
		db = cfg.get("database.names")
	}
	var out []dataset
	for _, entry := range cfg.list("table.include.list", "table.whitelist") {
		parts := strings.Split(entry, ".")
		if len(parts) != 2 || !literal(entry) {
			continue
		}
		if withSchema {
			if db == "" {
				continue
			}
			out = append(out, dataset{Type: "Table", Provider: provider, Path: []string{db, parts[0], parts[1]}, Host: host})
		} else {
			out = append(out, dataset{Type: "Table", Provider: provider, Path: parts, Host: host})
		}
	}
	return out
}

func debeziumCollections(cfg connectorConfig) []dataset {
	host := mongoHost(cfg.get("mongodb.connection.string"))
	if host == "" {
		hosts := cfg.get("mongodb.hosts")
		if _, rest, ok := strings.Cut(hosts, "/"); ok {
			hosts = rest
		}
		host = firstHost(hosts, "27017")
	}
	var out []dataset
	for _, entry := range cfg.list("collection.include.list", "collection.whitelist") {
		db, collection, ok := strings.Cut(entry, ".")
		if !ok || db == "" || collection == "" || !literal(entry) {
			continue
		}
		out = append(out, dataset{Type: "Collection", Provider: "MongoDB", Path: []string{db, collection}, Host: host})
	}
	return out
}

// literal reports whether an include list entry names one object rather than a regular expression.
func literal(entry string) bool {
	return !strings.ContainsAny(entry, `*+?[]()|^$\`)
}

// kafkaHost is the first bootstrap broker, lowercased and with Kafka's default port, the form the Kafka plugin binds to its zone.
func kafkaHost(servers string) string {
	first, _, _ := strings.Cut(servers, ",")
	first = strings.ToLower(strings.TrimSpace(first))
	if i := strings.Index(first, "://"); i >= 0 {
		first = first[i+3:]
	}
	if first == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(first); err != nil {
		return net.JoinHostPort(strings.Trim(first, "[]"), "9092")
	}
	return first
}

// mongoHost is the first host of a mongodb:// connection string, without its credentials.
func mongoHost(uri string) string {
	uri = strings.TrimSpace(uri)
	rest, ok := strings.CutPrefix(uri, "mongodb://")
	if !ok {
		if rest, ok = strings.CutPrefix(uri, "mongodb+srv://"); !ok {
			return ""
		}
	}
	rest, _, _ = strings.Cut(rest, "/")
	rest, _, _ = strings.Cut(rest, "?")
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	return firstHost(rest, "27017")
}

// firstHost is the first of a comma-separated host list, with the default port when it names none.
func firstHost(list, defaultPort string) string {
	first, _, _ := strings.Cut(list, ",")
	first = strings.TrimSpace(first)
	if first == "" {
		return ""
	}
	if h, p, err := net.SplitHostPort(first); err == nil {
		return hostPort(h, p, defaultPort)
	}
	return hostPort(strings.Trim(first, "[]"), "", defaultPort)
}

func urlHost(raw, defaultPort string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return hostPort(u.Hostname(), u.Port(), defaultPort)
}

// hostPort is the lowercase host:port, with the default port when none is given, or "" without a host.
func hostPort(host, port, defaultPort string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	if port == "" || port == "0" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}
