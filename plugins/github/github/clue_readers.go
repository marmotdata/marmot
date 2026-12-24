package github

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	// maxYAMLSteps bounds the keys looked at in one file, aliases and merges included, so a file built to unfold for ever ends the reading instead.
	maxYAMLSteps = 50_000
	// maxYAMLHops is how many aliases and merges in a row are followed.
	maxYAMLHops = 4
	// maxYAMLNesting is the deepest bracket or indentation parsed, well past any real config file.
	maxYAMLNesting = 60
	// maxYAMLItems is how many services, profiles or dependencies of one file are looked at.
	maxYAMLItems = 100
	// maxLineBytes is the longest line looked at outside YAML and JSON.
	maxLineBytes = 2000
)

// yamlFile walks a parsed file by the few keys asked for. Nothing is decoded into Go values, so aliases never unfold.
type yamlFile struct {
	root  *yaml.Node
	steps int
}

// parseYAML returns nil for a file that is broken or nested too deeply. What is wrong with it is not said, as the parser's errors quote the file.
func parseYAML(text string) *yamlFile {
	if nestedTooDeeply(text) {
		return nil
	}
	var doc yaml.Node
	if yaml.Unmarshal([]byte(text), &doc) != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	return &yamlFile{root: doc.Content[0], steps: maxYAMLSteps}
}

// nestedTooDeeply counts brackets and indentation without parsing. Brackets in strings and comments count too, which only a file nobody wrote by hand has enough of.
func nestedTooDeeply(text string) bool {
	open := 0
	for line := range strings.Lines(text) {
		if len(line)-len(strings.TrimLeft(line, " \t")) > 4*maxYAMLNesting || strings.Count(line, "- - ") > maxYAMLNesting || strings.Count(line, "? ") > maxYAMLNesting {
			return true
		}
		for _, c := range []byte(line) {
			switch c {
			case '[', '{':
				if open++; open > maxYAMLNesting {
					return true
				}
			case ']', '}':
				open = max(0, open-1)
			}
		}
	}
	return false
}

func (f *yamlFile) resolve(n *yaml.Node) *yaml.Node {
	for hop := 0; n != nil && n.Kind == yaml.AliasNode; hop++ {
		if hop == maxYAMLHops {
			return nil
		}
		n = n.Alias
	}
	return n
}

// get is the value of a key in a mapping, its merged mappings included.
func (f *yamlFile) get(n *yaml.Node, key string) *yaml.Node { return f.lookup(n, key, 0) }

func (f *yamlFile) lookup(n *yaml.Node, key string, hops int) *yaml.Node {
	if n = f.resolve(n); n == nil || n.Kind != yaml.MappingNode || hops > maxYAMLHops {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if f.steps--; f.steps < 0 {
			return nil
		}
		if n.Content[i].Kind == yaml.ScalarNode && n.Content[i].Value == key {
			return f.resolve(n.Content[i+1])
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "<<" {
			continue
		}
		merged := f.resolve(n.Content[i+1])
		if merged == nil {
			continue
		}
		sources := []*yaml.Node{merged}
		if merged.Kind == yaml.SequenceNode {
			sources = merged.Content
		}
		for _, s := range sources {
			if f.steps--; f.steps < 0 {
				return nil
			}
			if v := f.lookup(s, key, hops+1); v != nil {
				return v
			}
		}
	}
	return nil
}

// items are the values of a mapping or the entries of a sequence.
func (f *yamlFile) items(n *yaml.Node) []*yaml.Node {
	if n = f.resolve(n); n == nil {
		return nil
	}
	var out []*yaml.Node
	switch n.Kind {
	case yaml.SequenceNode:
		out = slices.Clone(n.Content[:min(len(n.Content), maxYAMLItems)])
	case yaml.MappingNode:
		for i := 1; i < len(n.Content) && len(out) < maxYAMLItems; i += 2 {
			out = append(out, n.Content[i])
		}
	}
	for i := range out {
		out[i] = f.resolve(out[i])
	}
	return out
}

// text is the scalar under a key, or "" when it is missing, long or no scalar.
func (f *yamlFile) text(n *yaml.Node, key string) string {
	return scalar(f.get(n, key))
}

func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || len(n.Value) > maxLineBytes {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

// readCompose keeps each service's image and published ports, and nothing else of the file. An image built from the repository itself is its own and names no source.
func readCompose(text string, add func(kind, value, service string)) {
	f := parseYAML(text)
	if f == nil {
		return
	}
	services := f.get(f.root, "services")
	if services == nil {
		// The first version of the format had the services at the top.
		services = f.resolve(f.root)
	}
	if services == nil || services.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < min(len(services.Content), 2*maxYAMLItems); i += 2 {
		name, s := services.Content[i].Value, services.Content[i+1]
		if !cleanService(name) {
			// What it runs is still worth telling.
			name = ""
		}
		image := f.text(s, "image")
		if image == "" || f.get(s, "build") != nil {
			continue
		}
		add(clueImage, imageName(image), name)
		for _, p := range f.items(f.get(s, "ports")) {
			if short := scalar(p); short != "" {
				add(cluePort, publishedPort(short), name)
			} else if published := f.text(p, "published"); published != "" {
				protocol := "tcp"
				if f.text(p, "protocol") == "udp" {
					protocol = "udp"
				}
				add(cluePort, publishedPort(published+":"+f.text(p, "target")+"/"+protocol), name)
			}
		}
	}
}

// profileHosts are the keys of a dbt profile that say where the data is, the first one set being the one kept.
var profileHosts = []string{"host", "account", "server", "project"}

// readDbtProfiles keeps each output's adapter and address, by allowed keys only. A value filled in by env_var is not in the file, so only the adapter is known.
func readDbtProfiles(text string, add func(kind, value string)) {
	f := parseYAML(text)
	if f == nil {
		return
	}
	for _, profile := range f.items(f.root) {
		for _, out := range f.items(f.get(profile, "outputs")) {
			adapter := f.text(out, "type")
			if !cluePatterns[clueAdapter].MatchString(adapter) {
				continue
			}
			add(clueAdapter, adapter)
			host := ""
			for _, key := range profileHosts {
				if host = strings.ToLower(f.text(out, key)); host != "" {
					break
				}
			}
			if !profileHost.MatchString(host) || placeholders.MatchString(host) || (clue{Kind: clueImage, Value: host}).mayHoldSecret() {
				continue
			}
			address := adapter + "://" + host
			if port := cleanPort(f.text(out, "port")); port != "" {
				address += ":" + port
			}
			for _, key := range []string{"database", "dbname", "catalog"} {
				if db := f.text(out, key); clueName.MatchString(db) && !mayBeSecret(db) {
					address += "/" + db
					break
				}
			}
			add(clueURL, address)
		}
	}
}

var (
	// profileHost is a host, a Snowflake account or a Google Cloud project, none of which needs a dot.
	profileHost = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}(?:\.[a-z0-9_-]{1,63}){0,8}$`)
	clueName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
)

// readDbtProject keeps the project's name.
func readDbtProject(text string, add func(kind, value string)) {
	if f := parseYAML(text); f != nil {
		add(clueDbt, f.text(f.root, "name"))
	}
}

// readChart keeps the names of the charts a Helm chart depends on.
func readChart(text string, add func(kind, value string)) {
	f := parseYAML(text)
	if f == nil {
		return
	}
	for _, d := range f.items(f.get(f.root, "dependencies")) {
		add(clueChart, f.text(d, "name"))
	}
}

var (
	terraformBlock    = regexp.MustCompile(`^\s*(resource|provider)\s+"?([a-z0-9_-]+)"?[\s{]`)
	requiredProviders = regexp.MustCompile(`^\s*required_providers\s*\{`)
	// terraformSource is a provider's address, read only in required_providers.
	terraformSource = regexp.MustCompile(`\bsource\s*=\s*"(?:registry\.(?:terraform\.io|opentofu\.org)/)?[A-Za-z0-9_-]+/([a-z0-9-]+)"`)
	heredoc         = regexp.MustCompile(`<<[-~]?\s*([A-Za-z_][A-Za-z0-9_]*)\s*$`)

	quotedText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// readTerraform keeps the names of providers and the types of resources, never an argument. It reads line by line, stepping over comments and heredocs.
func readTerraform(text string, add func(kind, value string)) {
	until, comment, required, depth := "", false, false, 0
	for line := range lines(text) {
		if until != "" {
			if strings.TrimSpace(line) == until {
				until = ""
			}
			continue
		}
		line, comment = code(line, comment, "/*", "//", "#")
		bare := quotedText.ReplaceAllString(line, `""`)
		if m := heredoc.FindStringSubmatch(bare); m != nil {
			until = m[1]
		}
		if m := terraformBlock.FindStringSubmatch(line); m != nil {
			if m[1] == "provider" {
				add(clueProvider, m[2])
			} else {
				add(clueResource, m[2])
			}
		}
		if !required && requiredProviders.MatchString(bare) {
			required, depth = true, 0
		}
		if required {
			if m := terraformSource.FindStringSubmatch(line); m != nil {
				add(clueProvider, m[1])
			}
			depth += strings.Count(bare, "{") - strings.Count(bare, "}")
			required = depth > 0
		}
	}
}

var (
	envLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Z][A-Z0-9_]{1,60})\s*[=:]\s*(.*)$`)
	// envTelling is a variable that says where something is or how to sign in to it, as SNOWFLAKE_ACCOUNT does and LOG_LEVEL does not.
	envTelling = regexp.MustCompile(`_(?:HOST|HOSTNAME|HOSTS|SERVER|SERVERS|BROKERS|ENDPOINT|URL|URI|DSN|CONN|CONNECTION_STRING|ACCOUNT|ACCOUNT_ID|PROJECT|PROJECT_ID|WAREHOUSE|DATABASE|DB|DBNAME|BUCKET|REGION|CLUSTER|CATALOG|ACCESS_KEY_ID|API_KEY|TOKEN|PASSWORD|CREDENTIALS)$`)
	// envMail is a variable of a mail server, which holds no data to catalog.
	envMail = regexp.MustCompile(`^(?:MAIL|SMTP|EMAIL|IMAP)`)
	// envSecret is a variable whose value is not looked at, not even for the scheme and host of a URL.
	envSecret = regexp.MustCompile(`SECRET|PASSW|TOKEN|KEY|CREDENTIAL|WEBHOOK|SALT|PRIVATE`)
)

// envComment is a comment after a value. A hash that may belong to a password is left in, as the address then loses its host.
var envComment = regexp.MustCompile(`\s+#(?:\s.*|[^@]*)$`)

// envValue is a value without its quotes and the comment after it.
func envValue(v string) string {
	return strings.Trim(strings.TrimSpace(envComment.ReplaceAllString(v, "")), `"'`)
}

// readEnvExample keeps the names of telling variables, and of a URL its scheme and host. No other value is kept, since people paste real ones into example files.
func readEnvExample(text string, add func(kind, value string)) {
	for line := range lines(text) {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if envTelling.MatchString(m[1]) && !envMail.MatchString(m[1]) {
			add(clueEnv, m[1])
		}
		if !envSecret.MatchString(m[1]) {
			// That something is reached over HTTP says nothing without its host.
			if address := addressOf(envValue(m[2])); address != "http://" && address != "https://" {
				add(clueURL, address)
			}
		}
	}
}

// code is a line without its comments: what follows a marker outside quotes, or for the marker /* what stands before the closing one. inside says that a comment of several lines is open.
func code(line string, inside bool, markers ...string) (string, bool) {
	var out strings.Builder
	quote := byte(0)
	for i := 0; i < len(line); i++ {
		if inside {
			end := strings.Index(line[i:], "*/")
			if end < 0 {
				return out.String(), true
			}
			i, inside = i+end+1, false
			continue
		}
		c := line[i]
		switch {
		case quote != 0 && c == '\\' && i+1 < len(line):
			out.WriteByte(c)
			i++
			c = line[i]
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0:
			at := slices.IndexFunc(markers, func(m string) bool { return strings.HasPrefix(line[i:], m) })
			if at >= 0 && markers[at] != "/*" {
				return out.String(), false
			}
			if at >= 0 {
				inside = true
				i++
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.String(), inside
}

// lines are the lines of a text, without those too long for anyone to have written.
func lines(text string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for line := range strings.Lines(text) {
			if line = strings.TrimRight(line, "\r\n"); len(line) <= maxLineBytes && !yield(line) {
				return
			}
		}
	}
}

// The packages that connect to a data system, by language. What is kept of a manifest is an entry of these lists and never its own text, so a dependency that is not listed is not told to Marmot.
var (
	npmDrivers = words(`pg pg-promise postgres mysql mysql2 mariadb mongodb mongoose redis ioredis snowflake-sdk mssql tedious oracledb cassandra-driver neo4j-driver
		@clickhouse/client @google-cloud/bigquery @google-cloud/storage @google-cloud/pubsub @databricks/sql kafkajs kafka-node @confluentinc/kafka-javascript amqplib nats
		@elastic/elasticsearch @opensearch-project/opensearch duckdb @duckdb/node-api trino-client @aws-sdk/client-s3 @aws-sdk/client-dynamodb @aws-sdk/client-sqs
		@aws-sdk/client-sns @aws-sdk/client-kinesis @aws-sdk/client-athena @aws-sdk/client-redshift-data aws-sdk @azure/storage-blob @azure/cosmos @influxdata/influxdb-client`)
	pythonDrivers = words(`psycopg psycopg2 psycopg2-binary asyncpg pg8000 pymysql mysqlclient mysql-connector-python aiomysql pymongo motor redis snowflake-connector-python
		snowflake-sqlalchemy snowflake-snowpark-python google-cloud-bigquery google-cloud-storage google-cloud-pubsub databricks-sql-connector databricks-connect delta-spark
		redshift-connector sqlalchemy-redshift clickhouse-connect clickhouse-driver cassandra-driver neo4j kafka-python confluent-kafka aiokafka pika nats-py elasticsearch
		opensearch-py trino presto-python-client duckdb pyodbc pymssql oracledb cx-oracle boto3 awswrangler azure-storage-blob azure-cosmos influxdb-client
		dbt-core dbt-postgres dbt-snowflake dbt-bigquery dbt-redshift dbt-databricks dbt-duckdb dbt-trino dbt-clickhouse dbt-athena apache-airflow dagster prefect
		apache-airflow-providers-snowflake apache-airflow-providers-google apache-airflow-providers-amazon apache-airflow-providers-postgres apache-airflow-providers-mysql
		apache-airflow-providers-databricks apache-airflow-providers-microsoft-azure mlflow apache-superset pyiceberg deltalake`)
	goDrivers = words(`github.com/jackc/pgx github.com/lib/pq github.com/go-sql-driver/mysql go.mongodb.org/mongo-driver github.com/redis/go-redis github.com/go-redis/redis
		github.com/gomodule/redigo github.com/snowflakedb/gosnowflake cloud.google.com/go/bigquery cloud.google.com/go/storage cloud.google.com/go/pubsub
		github.com/databricks/databricks-sql-go github.com/clickhouse/clickhouse-go github.com/gocql/gocql github.com/neo4j/neo4j-go-driver github.com/segmentio/kafka-go
		github.com/ibm/sarama github.com/shopify/sarama github.com/confluentinc/confluent-kafka-go github.com/twmb/franz-go github.com/rabbitmq/amqp091-go github.com/nats-io/nats.go
		github.com/elastic/go-elasticsearch github.com/opensearch-project/opensearch-go github.com/trinodb/trino-go-client github.com/microsoft/go-mssqldb
		github.com/aws/aws-sdk-go-v2/service/s3 github.com/aws/aws-sdk-go-v2/service/dynamodb github.com/aws/aws-sdk-go-v2/service/sqs github.com/aws/aws-sdk-go-v2/service/sns
		github.com/aws/aws-sdk-go-v2/service/kinesis github.com/aws/aws-sdk-go`)
	javaDrivers = words(`postgresql mysql-connector-java mysql-connector-j mariadb-java-client mongodb-driver-sync spring-boot-starter-data-mongodb spring-boot-starter-data-redis jedis
		lettuce-core snowflake-jdbc google-cloud-bigquery google-cloud-storage google-cloud-pubsub databricks-jdbc redshift-jdbc42 clickhouse-jdbc java-driver-core neo4j-java-driver
		kafka-clients kafka-streams spring-kafka amqp-client spring-boot-starter-amqp jnats elasticsearch-java opensearch-java trino-jdbc mssql-jdbc ojdbc8 ojdbc11 iceberg-core delta-core
		aws-java-sdk-s3 aws-java-sdk-dynamodb spring-boot-starter-data-elasticsearch`)
	rubyDrivers = words(`pg mysql2 mongo mongoid redis google-cloud-bigquery google-cloud-storage ruby-kafka rdkafka karafka bunny elasticsearch opensearch-ruby aws-sdk-s3
		aws-sdk-dynamodb aws-sdk-sqs cassandra-driver tiny_tds clickhouse-activerecord`)
	phpDrivers = words(`mongodb/mongodb predis/predis google/cloud-bigquery google/cloud-storage aws/aws-sdk-php elasticsearch/elasticsearch php-amqplib/php-amqplib
		opensearch-project/opensearch-php mongodb/laravel-mongodb ext-pdo_mysql ext-pdo_pgsql ext-mongodb ext-redis`)
	rustDrivers   = words(`tokio-postgres postgres mysql mysql_async mongodb redis rdkafka scylla neo4rs clickhouse elasticsearch opensearch lapin async-nats duckdb tiberius deltalake iceberg aws-sdk-s3 aws-sdk-dynamodb`)
	dotnetDrivers = words(`npgsql npgsql.entityframeworkcore.postgresql mysqlconnector mysql.data pomelo.entityframeworkcore.mysql mongodb.driver stackexchange.redis snowflake.data google.cloud.bigquery.v2
		confluent.kafka rabbitmq.client elastic.clients.elasticsearch microsoft.data.sqlclient microsoft.entityframeworkcore.sqlserver oracle.manageddataaccess.core clickhouse.client
		neo4j.driver cassandracsharpdriver awssdk.s3 awssdk.dynamodbv2 azure.storage.blobs microsoft.azure.cosmos`)
)

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}

func readPackageJSON(text string, add func(kind, value string)) {
	var manifest struct {
		Dependencies map[string]json.RawMessage `json:"dependencies"`
	}
	if json.Unmarshal([]byte(text), &manifest) != nil {
		return
	}
	for name := range manifest.Dependencies {
		if npmDrivers[name] {
			add(clueDriver, name)
		}
	}
}

var (
	// pythonLine is a line of requirements.txt or a key of Poetry's table, and pythonQuoted an entry of a list in pyproject.toml.
	pythonLine  = regexp.MustCompile(`^\s*["']?([A-Za-z0-9][A-Za-z0-9._-]*)["']?\s*(?:$|[\[=<>!~;# ])`)
	poetryTable = regexp.MustCompile(`^tool\.poetry\.(?:group\.["']?([A-Za-z0-9_-]+)["']?\.)?dependencies(?:\.["']?([A-Za-z0-9._-]+)["']?)?$`)
	// workGroup is a group of packages that only those who work on the project need.
	workGroup    = regexp.MustCompile(`(?i)^(?:dev|develop|development|tests?|testing|lint|linting|typing|types|docs?|ci|tools|build|release|format)(?:$|[_-])`)
	pythonQuoted = regexp.MustCompile(`["']([A-Za-z0-9][A-Za-z0-9._-]*)\s*[^"']*["']`)
	tomlTable    = regexp.MustCompile(`^\s*\[+([^\]]+)\]+\s*(?:#.*)?$`)
	projectList  = regexp.MustCompile(`^\s*dependencies\s*=\s*\[`)
	goModule     = regexp.MustCompile(`^\s*(?:require\s+)?([a-zA-Z0-9.-]+\.[a-z]+/[a-zA-Z0-9._/-]+)\s+v[0-9]`)
	majorSuffix  = regexp.MustCompile(`/v[0-9]+$`)
	mavenBlock   = regexp.MustCompile(`(?s)<dependency>(.*?)</dependency>`)
	mavenName    = regexp.MustCompile(`<artifactId>\s*([a-z0-9.-]+)\s*</artifactId>`)
	mavenTest    = regexp.MustCompile(`<scope>\s*test\s*</scope>`)
	xmlComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	gradleName   = regexp.MustCompile(`(?:^|[\s;{(])(?:implementation|api|compile|compileOnly|runtime|runtimeOnly)\b[^"';}]*["'](?:[A-Za-z0-9.-]+:([a-z0-9.-]+)(?::[^"']*)?["']|[A-Za-z0-9.-]+["']\s*,\s*name\s*[:=]\s*["']([a-z0-9.-]+)["'])`)

	gemLine    = regexp.MustCompile(`^\s*gem[\s(]+["']([A-Za-z0-9_-]+)["']`)
	gemGroup   = regexp.MustCompile(`^\s*group\b`)
	gemBlock   = regexp.MustCompile(`\bdo(?:\s*\|[^|]*\|)?\s*$|^\s*(?:if|unless|case|begin)\b`)
	gemTest    = regexp.MustCompile(`:(?:test|development)\b|["'](?:test|development)["']`)
	nugetName  = regexp.MustCompile(`<PackageReference\s(?:[^>]*\s)?Include\s*=\s*["']([A-Za-z0-9._-]+)["']`)
	cargoName  = regexp.MustCompile(`^\s*([a-z0-9_-]+)\s*(?:=|\.)`)
	cargoTable = regexp.MustCompile(`^\s*\[(.*)\]\s*$`)
)

// readPython reads a requirements.txt, or of a pyproject.toml the lists and tables of what the project itself needs.
func readPython(text string, add func(kind, value string)) {
	keep := func(name string) {
		if name = strings.ReplaceAll(strings.ToLower(name), "_", "-"); pythonDrivers[name] {
			add(clueDriver, name)
		}
	}
	toml, poetry, table, listed := false, false, "", false
	for line := range lines(text) {
		line, _ = code(line, false, "#")
		if m := tomlTable.FindStringSubmatch(line); m != nil && !listed {
			toml, table = true, strings.TrimSpace(m[1])
			p := poetryTable.FindStringSubmatch(table)
			needed := p != nil && !workGroup.MatchString(p[1])
			poetry = needed && p[2] == ""
			if needed {
				// A table of its own names its package in the heading.
				keep(p[2])
			}
			continue
		}
		if !toml || poetry {
			if m := pythonLine.FindStringSubmatch(line); m != nil {
				keep(m[1])
			}
			continue
		}
		if table == "project" && projectList.MatchString(line) {
			listed = true
			_, line, _ = strings.Cut(line, "[")
		}
		if listed {
			for _, m := range pythonQuoted.FindAllStringSubmatch(line, 50) {
				keep(m[1])
			}
			// An extra, as in psycopg[binary], has a bracket inside the quotes.
			listed = !strings.Contains(quotedText.ReplaceAllString(singleQuoted.ReplaceAllString(line, ""), ""), "]")
		}
	}
}

var singleQuoted = regexp.MustCompile(`'[^']*'`)

func readGoMod(text string, add func(kind, value string)) {
	for line := range lines(text) {
		if strings.HasSuffix(strings.TrimSpace(line), "// indirect") {
			continue
		}
		if m := goModule.FindStringSubmatch(line); m != nil {
			if name := majorSuffix.ReplaceAllString(strings.ToLower(m[1]), ""); goDrivers[name] {
				add(clueDriver, name)
			}
		}
	}
}

// readJava reads a pom.xml or a Gradle build, leaving out what is there for tests only.
func readJava(text string, add func(kind, value string)) {
	for _, block := range mavenBlock.FindAllStringSubmatch(xmlComment.ReplaceAllString(text, ""), 500) {
		if m := mavenName.FindStringSubmatch(block[1]); m != nil && javaDrivers[m[1]] && !mavenTest.MatchString(block[1]) {
			add(clueDriver, m[1])
		}
	}
	comment := false
	for line := range lines(text) {
		line, comment = code(line, comment, "/*", "//")
		for _, m := range gradleName.FindAllStringSubmatch(line, 50) {
			if javaDrivers[m[1]+m[2]] {
				add(clueDriver, m[1]+m[2])
			}
		}
	}
}

func readCargo(text string, add func(kind, value string)) {
	dependencies := false
	for line := range lines(text) {
		if m := cargoTable.FindStringSubmatch(line); m != nil {
			dependencies = strings.HasSuffix(m[1], "dependencies") && !strings.Contains(m[1], "dev-") && !strings.Contains(m[1], "build-")
			// [dependencies.redis] names the package in the heading itself.
			if _, name, found := strings.Cut(m[1], "dependencies."); found && !strings.Contains(m[1], "dev-") && rustDrivers[name] {
				add(clueDriver, name)
			}
			continue
		}
		if m := cargoName.FindStringSubmatch(line); dependencies && m != nil && rustDrivers[m[1]] {
			add(clueDriver, m[1])
		}
	}
}

func readGemfile(text string, add func(kind, value string)) {
	// open counts the blocks a line stands in, and skipped is the first of them that is for tests only.
	open, skipped := 0, 0
	for line := range lines(text) {
		line, _ = code(line, false, "#")
		if m := gemLine.FindStringSubmatch(line); m != nil && skipped == 0 && !gemTest.MatchString(line) && rubyDrivers[m[1]] {
			add(clueDriver, m[1])
		}
		if gemBlock.MatchString(line) {
			if open++; skipped == 0 && gemGroup.MatchString(line) && gemTest.MatchString(line) {
				skipped = open
			}
		} else if strings.TrimSpace(line) == "end" {
			if open == skipped {
				skipped = 0
			}
			open = max(0, open-1)
		}
	}
}

func readComposer(text string, add func(kind, value string)) {
	var manifest struct {
		Require map[string]json.RawMessage `json:"require"`
	}
	if json.Unmarshal([]byte(text), &manifest) != nil {
		return
	}
	for name := range manifest.Require {
		if name = strings.ToLower(name); phpDrivers[name] {
			add(clueDriver, name)
		}
	}
}

func readCsproj(text string, add func(kind, value string)) {
	for _, m := range nugetName.FindAllStringSubmatch(xmlComment.ReplaceAllString(text, ""), 500) {
		if name := strings.ToLower(m[1]); dotnetDrivers[name] {
			add(clueDriver, name)
		}
	}
}
