package redshift

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	_ "github.com/marmotdata/plugin-sdk/lineage/sql/redshift"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// createViewPattern finds the query inside a view definition Redshift returns as a whole CREATE statement, as it does for late-binding and materialised views.
var createViewPattern = regexp.MustCompile(`(?is)^\s*create\s+(?:or\s+replace\s+)?(?:materialized\s+)?view\s+.*?\s+as\s+((?:select|with|\().*)$`)

// noSchemaBindingPattern is the clause that ends a late-binding view's definition.
var noSchemaBindingPattern = regexp.MustCompile(`(?is)\s*with\s+no\s+schema\s+binding\s*;?\s*$`)

// viewQuery returns the query a view definition selects with, without the CREATE around it.
func viewQuery(definition string) string {
	q := strings.TrimSpace(definition)
	if m := createViewPattern.FindStringSubmatch(q); m != nil {
		q = m[1]
	}
	q = noSchemaBindingPattern.ReplaceAllString(q, "")
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(q), ";"))
}

// viewLineage parses every view and materialised view definition and adds a DEPENDS_ON edge, with column lineage, from each catalogued table or view it reads. A definition that does not parse gives no edge rather than failing the run, since the views themselves are catalogued either way.
func (d *discovery) viewLineage(ctx context.Context, objects map[objectKey]*object, order []objectKey) {
	var unread []unreadView
	byDatabase := map[string][]sqllineage.ExtractSource{}
	byKey := map[objectKey]sqllineage.ExtractSource{}
	for _, k := range order {
		o := objects[k]
		cols := map[string]string{}
		for _, c := range o.columns {
			name, _ := c["column_name"].(string)
			typ, _ := c["data_type"].(string)
			cols[name] = typ
		}
		byKey[k] = sqllineage.ExtractSource{MRN: o.mrn, Database: k.database, Schema: k.schema, Table: k.name, Columns: cols}
		byDatabase[k.database] = append(byDatabase[k.database], byKey[k])
	}
	var extractor sqllineage.Extractor
	for _, k := range order {
		o := objects[k]
		if o.definition == "" {
			continue
		}
		sources, defaultSchema := byDatabase[k.database], k.schema
		if len(o.reads) > 0 {
			sources = nil
			for _, read := range o.reads {
				if source, ok := byKey[read]; ok {
					sources = append(sources, source)
				}
				// A name without a schema is one on the login's search path, which is public unless somebody set it.
				if read.schema == "public" {
					defaultSchema = "public"
				}
			}
		}
		result, err := inTime(ctx, viewLimit, func(ctx context.Context) (map[string][]pluginsdk.ColumnEdge, error) {
			return extractor.Extract(ctx, sqllineage.ExtractRequest{
				SQL:             viewQuery(o.definition),
				Dialect:         "redshift",
				DefaultDatabase: k.database,
				DefaultSchema:   defaultSchema,
				Sources:         sources,
			})
		})
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			unread = append(unread, unreadView{o.mrn, k.String()})
			continue
		}
		if err != nil {
			log.Info().Err(err).Str("view", k.String()).Msg("View definition did not parse; no lineage for it")
			continue
		}
		for _, source := range sortedKeys(result) {
			d.addEdge(source, o.mrn, "DEPENDS_ON", result[source])
		}
	}
	d.notRead = viewsNotRead(unread)
}

// viewReads notes the tables Redshift recorded that each view reads. A materialised view may read only the table its own rows are kept in, which says nothing of where they come from.
func (d *discovery) viewReads(ctx context.Context, database string, objects map[objectKey]*object) error {
	res, err := d.read(ctx, database, sqlViewReads)
	if err != nil {
		return fmt.Errorf("reading view dependencies: %w", err)
	}
	for _, r := range res.rows {
		r := row(r)
		if o := objects[objectKey{database, r.str(0), r.str(1)}]; o != nil && !strings.HasPrefix(r.str(3), mvStoragePrefix) {
			o.reads = append(o.reads, objectKey{database, r.str(2), r.str(3)})
		}
	}
	return nil
}

// externalLineage adds a FEEDS edge from the S3 bucket a Spectrum table reads, named as the S3 plugin names it, and from the Glue table behind it when its external schema is a Glue Data Catalog database, named as the Glue plugin names it.
func (d *discovery) externalLineage(e *externalTable) {
	if bucket := s3Bucket(e.location); bucket != "" {
		d.addEdge(mrn.Asset("Bucket", "S3", bucket).WithZone(d.config.S3Zone).String(), e.object.mrn, "FEEDS", nil)
	}
	if e.glueBacked && e.glueDatabase != "" {
		d.addEdge(mrn.Asset("Table", "Glue", e.glueDatabase, e.object.key.name).WithZone(d.config.GlueZone).String(), e.object.mrn, "FEEDS", nil)
	}
}

// s3Bucket returns the bucket of an s3:// location, or "" for anything else.
func s3Bucket(location string) string {
	rest, ok := strings.CutPrefix(location, "s3://")
	if !ok {
		return ""
	}
	bucket, _, _ := strings.Cut(rest, "/")
	return bucket
}

// tableLineage reads the query history of one database for statements that scanned one table while inserting into another, and adds a FEEDS edge for each pair of catalogued tables.
func (d *discovery) tableLineage(ctx context.Context, database string, objects map[objectKey]*object) error {
	res, err := d.run.query(ctx, database, sqlTableLineage(d.config.TableLineageDays), nil, 0)
	if err != nil {
		return err
	}
	byID := map[int64]*object{}
	for k, o := range objects {
		if k.database == database && o.tableID != 0 {
			byID[o.tableID] = o
		}
	}
	for _, r := range res.rows {
		r := row(r)
		source, target := byID[r.int(0)], byID[r.int(1)]
		if source == nil || target == nil {
			continue
		}
		d.addEdge(source.mrn, target.mrn, "FEEDS", nil)
	}
	return nil
}

func sortedKeys(m map[string][]pluginsdk.ColumnEdge) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
