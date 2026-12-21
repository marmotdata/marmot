package atlan

import (
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Atlan catalogues other systems: a Table in a snowflake connection is a Snowflake table. The plugin names such assets the way the technology's own Marmot plugin does, looked up in the SDK's shared projection table, so the two merge. Every Atlan qualified name starts with its connection, default/<connector>/<epoch>, and SQL assets continue with the database, schema and object, as stored in the source: the connector picks the technology and the rest gives the levels. An asset of a type or connector with no native Marmot plugin, or whose qualified name does not parse, keeps Atlan's own naming under the Atlan provider.

const providerAtlan = "Atlan"

// placement is where an asset lands in Marmot.
type placement struct {
	// mrn is the asset's MRN without a zone.
	mrn mrn.MRN
	// assetType and provider are the asset's type and provider.
	assetType, provider string
	// native is set when the MRN is the one a native Marmot plugin gives the same object.
	native bool
	// connection is the qualified name of the Atlan connection the asset belongs to, which connection_zones is keyed by.
	connection string
}

// sqlConnectors are the Atlan connectors whose qualified names run connection/database/schema/object and whose native plugin names tables by all three levels, mapped to the projection of that plugin.
var sqlConnectors = map[string]string{
	"snowflake":  "snowflake",
	"databricks": "databricks",
	"redshift":   "redshift",
	"postgres":   "postgres",
	"bigquery":   "bigquery",
	"mssql":      "mssql",
}

// kafkaConnectors are the Atlan connectors for Kafka clusters, whose topics the kafka plugin names by topic name.
var kafkaConnectors = map[string]bool{"kafka": true, "confluent-kafka": true, "redpanda-kafka": true}

// splitQN splits an Atlan qualified name into its connection, the connector it names, and the levels below the connection.
func splitQN(qn string) (connection, connector string, levels []string) {
	parts := strings.Split(qn, "/")
	if len(parts) < 3 || parts[1] == "" || parts[2] == "" {
		return "", "", nil
	}
	return strings.Join(parts[:3], "/"), strings.ToLower(parts[1]), parts[3:]
}

// place maps an asset, known by its type, qualified name and name, to its MRN. name may be empty when only a reference's qualified name is known.
func place(typeName, qn, name string) placement {
	connection, connector, levels := splitQN(qn)
	if p, ok := placeNative(typeName, connector, levels, name); ok {
		p.connection = connection
		return p
	}
	return fallback(typeName, qn, connection)
}

func placeNative(typeName, connector string, levels []string, name string) (placement, bool) {
	for _, l := range levels {
		if l == "" {
			return placement{}, false
		}
	}
	if key, ok := sqlConnectors[connector]; ok {
		p, _ := projection.Lookup(key)
		native := func(m mrn.MRN, assetType string) (placement, bool) {
			return placement{mrn: m, assetType: assetType, provider: p.TableProvider, native: true}, true
		}
		switch {
		case typeName == "Database" && len(levels) == 1:
			if p.Group != projection.GroupDatabase {
				// BigQuery's database is the project, which the bigquery plugin does not catalogue.
				return placement{}, false
			}
			return native(mrn.Asset(p.GroupType, p.TableProvider, levels[0]), p.GroupType)
		case typeName == "Schema" && len(levels) == 2:
			if p.Group == projection.GroupSchema {
				return native(mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(levels[0], levels[1])...), p.GroupType)
			}
			if connector == "snowflake" {
				return native(mrn.Asset("Schema", p.TableProvider, levels[0], levels[1]), "Schema")
			}
			return placement{}, false
		case len(levels) == 3:
			assetType := ""
			switch typeName {
			case "Table", "SnowflakeDynamicTable":
				assetType = p.TableType
			case "View", "MaterialisedView":
				assetType = "View"
			default:
				return placement{}, false
			}
			return native(p.TableMRN(assetType, levels[0], levels[1], levels[2]), assetType)
		}
		return placement{}, false
	}

	switch {
	case typeName == "KafkaTopic" && kafkaConnectors[connector]:
		// default/kafka/<epoch>/topic/<name>
		topic := name
		if topic == "" && len(levels) == 2 && levels[0] == "topic" {
			topic = levels[1]
		}
		if topic == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("kafka")
		return placement{mrn: mrn.Asset(p.TopicType, p.Provider, topic), assetType: p.TopicType, provider: p.Provider, native: true}, true

	case typeName == "S3Bucket" && connector == "s3":
		// default/s3/<epoch>/<bucket ARN or name>
		bucket := name
		if bucket == "" && len(levels) > 0 {
			bucket = levels[len(levels)-1]
			if i := strings.LastIndex(bucket, ":::"); i >= 0 {
				bucket = bucket[i+3:]
			}
		}
		if bucket == "" || strings.ContainsAny(bucket, ":/") {
			return placement{}, false
		}
		p, _ := projection.Lookup("s3")
		return placement{mrn: mrn.Asset(p.ContainerType, p.Provider, bucket), assetType: p.ContainerType, provider: p.Provider, native: true}, true
	}
	return placement{}, false
}

// fallback names an asset Atlan owns, or one no native plugin names the same way: by its type and qualified name, under Atlan.
func fallback(typeName, qn, connection string) placement {
	assetType := assetTypeOf(typeName)
	return placement{mrn: mrn.Asset(assetType, providerAtlan, qn), assetType: assetType, provider: providerAtlan, connection: connection}
}

// assetTypeOf turns an Atlan type name into an asset type from its last word: DbtModel is a Model, LookerDashboard a Dashboard, PowerBIReport a Report and MaterialisedView a View.
func assetTypeOf(typeName string) string {
	r := []rune(strings.TrimSpace(typeName))
	if len(r) == 0 {
		return "Asset"
	}
	end := len(r)
	i := end
	for i > 0 && !unicode.IsUpper(r[i-1]) {
		i--
	}
	if i == 0 {
		// No capital letter: the whole name, capitalised.
		r[0] = unicode.ToUpper(r[0])
		return string(r)
	}
	start := i - 1
	if i == end {
		// The name ends in capitals, such as an acronym: take the whole run.
		for start > 0 && unicode.IsUpper(r[start-1]) {
			start--
		}
	}
	return string(r[start:end])
}
