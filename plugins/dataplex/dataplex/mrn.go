package dataplex

import (
	"net"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Dataplex describes resources that live elsewhere: an entry in the @bigquery entry group is a BigQuery table. Every entry and every lineage endpoint carries a fully qualified name such as bigquery:project.dataset.table, and the plugin names the resource the way the technology's own Marmot plugin does, looked up in the SDK's shared projection table, so the two merge. A name of a system with no native plugin, or one that does not parse, keeps Dataplex's own naming.

const providerDataplex = "Dataplex"

// placement is where an entry or lineage endpoint lands in Marmot.
type placement struct {
	// mrn is the asset's MRN without a zone.
	mrn mrn.MRN
	// assetType and provider are the asset's type and provider.
	assetType, provider string
	// native is set when the MRN is the one a native Marmot plugin gives the same object.
	native bool
	// system is the FQN's system, such as bigquery or gcs, and project the Google Cloud project it names, if any; system_zones is keyed by either.
	system, project string
	// host is the host:port Marmot resolves to a zone for a system outside Google Cloud addressed by its DNS name.
	host string
}

// splitFQN splits a fully qualified name into its system, the optional kind that follows it (topic in pubsub:topic:p.t) and its dot-separated segments. A segment holding a reserved character is wrapped in backticks, with a doubled backtick for a literal one.
func splitFQN(fqn string) (system, kind string, segments []string, ok bool) {
	head, rest, found := cutUnquoted(fqn, ':')
	if !found || head == "" {
		return "", "", nil, false
	}
	system = strings.ToLower(head)
	if k, r, found := cutUnquoted(rest, ':'); found && !strings.HasPrefix(rest, "`") && isWord(k) {
		kind, rest = strings.ToLower(k), r
	}
	var cur strings.Builder
	quoted := false
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		switch {
		case ch == '`' && quoted && i+1 < len(rest) && rest[i+1] == '`':
			cur.WriteByte('`')
			i++
		case ch == '`':
			quoted = !quoted
		case ch == '.' && !quoted:
			segments = append(segments, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(ch)
		}
	}
	if quoted {
		return "", "", nil, false
	}
	segments = append(segments, cur.String())
	for _, s := range segments {
		if s == "" {
			return "", "", nil, false
		}
	}
	return system, kind, segments, true
}

// cutUnquoted cuts s at the first sep outside backticks.
func cutUnquoted(s string, sep byte) (before, after string, found bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '`':
			quoted = !quoted
		case sep:
			if !quoted {
				return s[:i], s[i+1:], true
			}
		}
	}
	return s, "", false
}

func isWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

// place maps a fully qualified name to the MRN of the native Marmot asset for the same object. entryType is the Dataplex entry type, which tells a view from a table, or "" for a lineage endpoint. forLineage maps a Cloud Storage path to its bucket, the asset the gcs plugin catalogues, since lineage to a path is lineage to its bucket.
func place(fqn, entryType string, forLineage bool) (placement, bool) {
	system, kind, seg, ok := splitFQN(fqn)
	if !ok {
		return placement{}, false
	}
	et := strings.ToLower(entryTypeID(entryType))
	isView := strings.Contains(et, "view")
	switch system {
	case "bigquery":
		if kind != "" {
			// Routines, connections and sharded tables have no counterpart in plugins/bigquery.
			return placement{}, false
		}
		p, _ := projection.Lookup("bigquery")
		switch len(seg) {
		case 2:
			return placement{mrn: mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(seg[0], seg[1])...), assetType: p.GroupType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		case 3:
			assetType := p.TableType
			if isView {
				assetType = "View"
			} else if strings.Contains(et, "external") {
				assetType = p.ExternalTableType
			}
			return placement{mrn: p.TableMRN(assetType, seg[0], seg[1], seg[2]), assetType: assetType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		}

	case "gcs":
		if kind != "" || len(seg) > 1 && !forLineage {
			// A folder or fileset entry has no counterpart in plugins/gcs; lineage to it lands on its bucket.
			return placement{}, false
		}
		p, _ := projection.Lookup("gcs")
		return placement{mrn: mrn.Asset(p.ContainerType, p.Provider, seg[0]), assetType: p.ContainerType, provider: p.Provider, native: true, system: system}, true

	case "pubsub":
		if len(seg) != 2 {
			return placement{}, false
		}
		p, _ := projection.Lookup("pubsub")
		var assetType string
		switch kind {
		case "topic":
			assetType = p.TopicType
		case "subscription":
			assetType = "Subscription"
		default:
			return placement{}, false
		}
		return placement{mrn: mrn.Asset(assetType, p.Provider, seg[1]), assetType: assetType, provider: p.Provider, native: true, system: system, project: seg[0]}, true

	case "bigtable":
		p, _ := projection.Lookup("bigtable")
		switch len(seg) {
		case 2:
			return placement{mrn: mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(seg[0], seg[1])...), assetType: p.GroupType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		case 3:
			return placement{mrn: p.TableMRN(p.TableType, seg[0], seg[1], seg[2]), assetType: p.TableType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		}

	case "spanner":
		// plugins/spanner names everything from the project down, without the instance configuration: project.instance[.database[.table]]. The projection table has no Spanner entry, so the levels are built here.
		pl := placement{provider: "Spanner", native: true, system: system, project: seg[0]}
		switch len(seg) {
		case 3:
			pl.assetType = "Instance"
		case 4:
			pl.assetType = "Database"
		case 5:
			pl.assetType = "Table"
			if isView {
				pl.assetType = "View"
			}
		default:
			return placement{}, false
		}
		pl.mrn = mrn.Asset(pl.assetType, pl.provider, append([]string{seg[0]}, seg[2:]...)...)
		return pl, true

	case "cloudsql_mysql":
		// project.location.instance.schema.table, named schema.table as plugins/mysql does.
		p, _ := projection.Lookup("mysql")
		switch len(seg) {
		case 4:
			return placement{mrn: mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath("", seg[3])...), assetType: p.GroupType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		case 5:
			return placement{mrn: p.TableMRN(tableOrView(p, isView), "", seg[3], seg[4]), assetType: tableOrView(p, isView), provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		}

	case "cloudsql_postgresql":
		// project.location.instance.database.schema.table, named database.schema.table as plugins/postgresql does.
		p, _ := projection.Lookup("postgresql")
		switch len(seg) {
		case 4:
			return placement{mrn: mrn.Asset(p.GroupType, p.TableProvider, seg[3]), assetType: p.GroupType, provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		case 6:
			return placement{mrn: p.TableMRN(tableOrView(p, isView), seg[3], seg[4], seg[5]), assetType: tableOrView(p, isView), provider: p.TableProvider, native: true, system: system, project: seg[0]}, true
		}

	case "dataproc_metastore":
		// project.location.service.database.table: a Hive metastore, named database.table as plugins/hive does.
		if len(seg) < 4 {
			return placement{}, false
		}
		return placeHive(system, seg[0], seg[3:], "")

	case "hive_metastore":
		// dns.database.table
		if len(seg) < 2 {
			return placement{}, false
		}
		return placeHive(system, "", seg[1:], seg[0])
	}
	return placeExternal(system, seg, isView)
}

func tableOrView(p projection.Projection, isView bool) string {
	if isView {
		return "View"
	}
	return p.TableType
}

func placeHive(system, project string, seg []string, host string) (placement, bool) {
	p, _ := projection.Lookup("hive")
	pl := placement{provider: p.TableProvider, native: true, system: system, project: project, host: hostPort(host, "")}
	switch len(seg) {
	case 1:
		pl.assetType, pl.mrn = p.GroupType, mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath("", seg[0])...)
	case 2:
		pl.assetType, pl.mrn = p.TableType, p.TableMRN(p.TableType, "", seg[0], seg[1])
	default:
		return placement{}, false
	}
	return pl, true
}

// defaultPorts are the ports Marmot's own plugins bind a system's zone to when an FQN gives only a DNS name.
var defaultPorts = map[string]string{"postgresql": "5432", "mysql": "3306", "sqlserver": "1433", "kafka": "9092"}

// placeExternal maps the FQNs Dataplex gives systems outside Google Cloud, which lineage from OpenLineage and custom entries carry.
func placeExternal(system string, seg []string, isView bool) (placement, bool) {
	switch system {
	case "snowflake", "postgresql", "sqlserver", "databricks", "trino":
		// account|dns|metastore.database.schema.table
		tech := map[string]string{"snowflake": "snowflake", "postgresql": "postgresql", "sqlserver": "mssql", "databricks": "databricks", "trino": "trino"}[system]
		if len(seg) != 4 {
			return placement{}, false
		}
		p, _ := projection.Lookup(tech)
		pl := placement{assetType: tableOrView(p, isView), provider: p.TableProvider, native: true, system: system}
		if system == "postgresql" || system == "sqlserver" || system == "trino" {
			pl.host = hostPort(seg[0], defaultPorts[system])
		}
		pl.mrn = p.TableMRN(pl.assetType, seg[1], seg[2], seg[3])
		return pl, true
	case "mysql":
		// dns.schema.table
		if len(seg) != 3 {
			return placement{}, false
		}
		p, _ := projection.Lookup("mysql")
		at := tableOrView(p, isView)
		return placement{mrn: p.TableMRN(at, "", seg[1], seg[2]), assetType: at, provider: p.TableProvider, native: true, system: system, host: hostPort(seg[0], defaultPorts[system])}, true
	case "redshift":
		// cluster.region.port.database.schema.table
		if len(seg) != 6 {
			return placement{}, false
		}
		p, _ := projection.Lookup("redshift")
		at := tableOrView(p, isView)
		return placement{mrn: p.TableMRN(at, seg[3], seg[4], seg[5]), assetType: at, provider: p.TableProvider, native: true, system: system}, true
	case "kafka":
		// dns.topic
		if len(seg) != 2 {
			return placement{}, false
		}
		p, _ := projection.Lookup("kafka")
		return placement{mrn: mrn.Asset(p.TopicType, p.Provider, seg[1]), assetType: p.TopicType, provider: p.Provider, native: true, system: system, host: hostPort(seg[0], defaultPorts[system])}, true
	case "s3":
		// bucket[.path]; lineage to a path lands on its bucket.
		p, _ := projection.Lookup("s3")
		return placement{mrn: mrn.Asset(p.ContainerType, p.Provider, seg[0]), assetType: p.ContainerType, provider: p.Provider, native: true, system: system}, true
	}
	return placement{}, false
}

// hostPort adds the default port to a DNS name that has none.
func hostPort(dns, port string) string {
	dns = strings.ToLower(strings.TrimSpace(dns))
	if dns == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(dns); err == nil || port == "" {
		return dns
	}
	return net.JoinHostPort(dns, port)
}

// entryTypeID returns the last part of an entry type's resource name, such as bigquery-table in projects/dataplex-types/locations/global/entryTypes/bigquery-table.
func entryTypeID(entryType string) string {
	if i := strings.LastIndex(entryType, "/"); i >= 0 {
		return entryType[i+1:]
	}
	return entryType
}

// assetTypeOf turns an entry type or a free-form type into an asset type from its last word: customer-dataset is a Dataset, ml_feature_table a Table.
func assetTypeOf(t string) string {
	words := strings.FieldsFunc(t, func(r rune) bool { return r == '_' || r == '-' || r == ' ' || r == '.' })
	if len(words) == 0 {
		return "Entry"
	}
	last := []rune(strings.ToLower(words[len(words)-1]))
	last[0] = unicode.ToUpper(last[0])
	return string(last)
}
