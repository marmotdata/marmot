package glue

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/glue/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Lineage the catalog itself states: a database contains its tables, an S3 bucket feeds a table whose data lives in it, and a table a crawler read through a connection, or a federated table, is fed by the table it describes in that system. Job scripts are not parsed and Glue has no public lineage API, so jobs draw no lineage here; the Glue Pipelines plugin links workflows, jobs and crawlers.

// classificationTechnology maps the classifications Glue gives tables it crawled through a connection onto the technology names projection.Lookup knows, where the two differ.
var classificationTechnology = map[string]string{
	"sqlserver":  "mssql",
	"documentdb": "mongodb",
}

// tableLineage returns the edges one catalogued table draws.
func (s *Source) tableLineage(dbName, tableMRN string, table types.Table) []pluginsdk.LineageEdge {
	var edges []pluginsdk.LineageEdge
	if s.config.DiscoverDatabases {
		edges = append(edges, pluginsdk.LineageEdge{Source: s.config.AssetMRN("Database", "Glue", dbName), Target: tableMRN, Type: "CONTAINS"})
	}
	location := ""
	if table.StorageDescriptor != nil {
		location = safeStr(table.StorageDescriptor.Location)
	}
	if bucket := s3Bucket(addressName(location)); bucket != "" {
		edges = append(edges, pluginsdk.LineageEdge{Source: mrn.Asset("Bucket", "S3", bucket).String(), Target: tableMRN, Type: "FEEDS"})
	}
	if source, ok := sourceTableMRN(table); ok {
		edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: tableMRN, Type: "FEEDS"})
	}
	return edges
}

// s3Bucket returns the bucket of an s3:// location, or "" for anything else.
func s3Bucket(location string) string {
	for _, scheme := range []string{"s3://", "s3a://", "s3n://"} {
		if rest, ok := strings.CutPrefix(location, scheme); ok {
			bucket, _, _ := strings.Cut(rest, "/")
			return bucket
		}
	}
	return ""
}

// sourceTableMRN returns the MRN the native plugin gives the table a Glue table describes in another system: a federated table, a table a crawler read through a JDBC or MongoDB connection, whose location is the source's qualified name, or a DynamoDB table, whose location is its ARN. It is false for a table whose data Glue keeps in object storage, or a technology Marmot has no MRN form for. The MRN has no zone, as the Glue catalog does not say which Marmot pipeline catalogues the source.
func sourceTableMRN(table types.Table) (string, bool) {
	if f := table.FederatedTable; f != nil {
		levels := qualifiedLevels(safeStr(f.Identifier))
		if len(levels) == 1 && safeStr(f.DatabaseIdentifier) != "" {
			levels = append(qualifiedLevels(safeStr(f.DatabaseIdentifier)), levels...)
		}
		return nativeTableMRN(safeStr(f.ConnectionType), levels)
	}
	classification := strings.ToLower(strings.TrimSpace(table.Parameters["classification"]))
	location := ""
	if table.StorageDescriptor != nil {
		location = safeStr(table.StorageDescriptor.Location)
	}
	switch {
	case classification == "dynamodb":
		return nativeTableMRN(classification, qualifiedLevels(location))
	case table.Parameters["connectionName"] != "":
		return nativeTableMRN(classification, qualifiedLevels(location))
	}
	return "", false
}

// qualifiedLevels splits a qualified name into its levels, outermost first. An ARN gives its last resource segment alone, as in arn:aws:dynamodb:eu-west-1:123456789012:table/orders.
func qualifiedLevels(name string) []string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if strings.HasPrefix(name, "arn:") {
		if i := strings.LastIndex(name, "/"); i >= 0 {
			return []string{name[i+1:]}
		}
		return []string{name[strings.LastIndex(name, ":")+1:]}
	}
	levels := strings.Split(name, ".")
	for _, l := range levels {
		if l == "" {
			return nil
		}
	}
	return levels
}

// nativeTableMRN maps a technology and the levels of a qualified name onto the table MRN that technology's plugin produces. Three levels are database, schema and table; two are schema and table, the way MySQL names a table by its database; one is the table.
func nativeTableMRN(technology string, levels []string) (string, bool) {
	tech := strings.ToLower(strings.TrimSpace(technology))
	if alias, ok := classificationTechnology[tech]; ok {
		tech = alias
	}
	p, ok := projection.Lookup(tech)
	if !ok || p.TableProvider == "Glue" || p.TableProvider == "S3" {
		return "", false
	}
	var database, schema, name string
	switch len(levels) {
	case 1:
		name = levels[0]
	case 2:
		schema, name = levels[0], levels[1]
	case 3:
		database, schema, name = levels[0], levels[1], levels[2]
	default:
		return "", false
	}
	return p.TableMRN(p.TableType, database, schema, name).String(), true
}
