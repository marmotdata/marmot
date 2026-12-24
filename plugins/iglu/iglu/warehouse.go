package iglu

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Warehouses Snowplow loads into, by the loader that names their tables and columns.
const (
	warehouseSnowflake  = "snowflake"
	warehouseBigQuery   = "bigquery"
	warehouseDatabricks = "databricks"
	warehouseRedshift   = "redshift"

	// eventsTable is the table the Snowflake, BigQuery and Databricks loaders write every event to.
	eventsTable = "events"
	// defaultAtomicSchema is the schema Snowplow's loaders write to unless set up otherwise.
	defaultAtomicSchema = "atomic"
)

var warehouses = []string{warehouseSnowflake, warehouseBigQuery, warehouseDatabricks, warehouseRedshift}

// WarehouseConfig names the warehouse a Snowplow pipeline using this registry loads into.
type WarehouseConfig struct {
	Technology        string `json:"technology,omitempty" label:"Warehouse" description:"Warehouse the Snowplow pipeline that uses this registry loads into: snowflake, bigquery, databricks or redshift. Leave empty for no warehouse lineage." validate:"omitempty,oneof=snowflake bigquery databricks redshift"`
	Database          string `json:"database,omitempty" label:"Database" description:"Database the loader writes to: the Snowflake or Redshift database, the BigQuery project or the Databricks catalog."`
	Schema            string `json:"schema,omitempty" label:"Atomic schema" description:"Schema, or BigQuery dataset, that holds the events table." default:"atomic"`
	Zone              string `json:"zone,omitempty" label:"Warehouse zone" description:"Marmot zone the warehouse's own plugin catalogs it in."`
	LegacyColumnNames bool   `json:"legacy_column_names,omitempty" label:"BigQuery Loader 1.x column names" description:"Name BigQuery columns by full version, such as _1_0_0, as BigQuery Loader 1.x and 2.x in legacy mode do." default:"false"`
}

func (w *WarehouseConfig) validate() error {
	w.Technology = strings.ToLower(strings.TrimSpace(w.Technology))
	w.Database, w.Schema, w.Zone = strings.TrimSpace(w.Database), strings.TrimSpace(w.Schema), strings.TrimSpace(w.Zone)
	if w.Technology == "" {
		// The form for a new pipeline always sends the default schema, which chooses nothing.
		if w.Database != "" || (w.Schema != "" && w.Schema != defaultAtomicSchema) || w.Zone != "" || w.LegacyColumnNames {
			return errors.New("warehouse: set technology as well as the database")
		}
		return nil
	}
	if !slices.Contains(warehouses, w.Technology) {
		return fmt.Errorf("warehouse.technology: %q is not one of %s", w.Technology, strings.Join(warehouses, ", "))
	}
	if w.Database == "" {
		return errors.New("warehouse.database: needed with a warehouse technology")
	}
	if w.Schema == "" {
		w.Schema = defaultAtomicSchema
	}
	if w.LegacyColumnNames && w.Technology != warehouseBigQuery {
		return errors.New("warehouse.legacy_column_names is only used for BigQuery")
	}
	return nil
}

// warehouseTarget is a table a Snowplow loader writes one schema to, and for the loaders that give each schema a column of the events table, those columns.
type warehouseTarget struct {
	MRN      string
	Provider string
	Table    string
	Columns  []string
}

// warehouseTargets maps a schema and its versions to where Snowplow's loader for the configured warehouse puts it, following Snowplow's documented naming. It is the only place warehouse names and MRNs are built.
//
// Snowflake, BigQuery and Databricks keep every event in one events table, with a column per schema and major version: unstruct_event_<vendor>_<name>_<model> when the schema is sent as an event and contexts_<vendor>_<name>_<model> when it is sent as an entity. A registry does not say which way a schema is used, so both columns are named. BigQuery Loader 1.x, and 2.x in legacy mode, put the full version in the column instead. Redshift's loader gives each schema and major version its own table, <vendor>_<name>_<model>, in the atomic schema.
func warehouseTargets(w WarehouseConfig, f schemaFamily, versions []schemaVer) []warehouseTarget {
	if w.Technology == "" || len(versions) == 0 {
		return nil
	}
	base := snakeCase(f.Vendor) + "_" + snakeCase(f.Name)
	var suffixes []string
	for _, v := range versions {
		s := strconv.Itoa(v.Model)
		if w.LegacyColumnNames {
			s = fmt.Sprintf("%d_%d_%d", v.Model, v.Revision, v.Addition)
		}
		if !slices.Contains(suffixes, s) {
			suffixes = append(suffixes, s)
		}
	}
	p, _ := projection.Lookup(w.Technology)
	table := func(name string) warehouseTarget {
		db, schema := w.Database, w.Schema
		if w.Technology == warehouseSnowflake {
			// The loader creates unquoted identifiers, which Snowflake stores upper-case.
			db, schema, name = strings.ToUpper(db), strings.ToUpper(schema), strings.ToUpper(name)
		}
		return warehouseTarget{MRN: p.TableMRN(p.TableType, db, schema, name).WithZone(w.Zone).String(), Provider: p.TableProvider, Table: name}
	}

	if w.Technology == warehouseRedshift {
		out := make([]warehouseTarget, 0, len(suffixes))
		for _, s := range suffixes {
			out = append(out, table(base+"_"+s))
		}
		return out
	}
	t := table(eventsTable)
	for _, s := range suffixes {
		for _, prefix := range []string{"unstruct_event_", "contexts_"} {
			col := prefix + base + "_" + s
			if w.Technology == warehouseSnowflake {
				col = strings.ToUpper(col)
			}
			t.Columns = append(t.Columns, col)
		}
	}
	return []warehouseTarget{t}
}

var (
	acronymBoundary = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	wordBoundary    = regexp.MustCompile(`([a-z\d])([A-Z])`)
)

// snakeCase is how Snowplow's loaders turn a vendor or name into part of a table or column name: camelCase split into words, dots and hyphens to underscores, all lower case.
func snakeCase(s string) string {
	s = acronymBoundary.ReplaceAllString(s, "${1}_${2}")
	s = wordBoundary.ReplaceAllString(s, "${1}_${2}")
	s = strings.NewReplacer("-", "_", ".", "_").Replace(s)
	return strings.ToLower(s)
}
