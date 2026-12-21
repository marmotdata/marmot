package bigquery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/api/iterator"
)

// previewRows is how many rows a preview shows.
const previewRows = 20

// previewTimeout bounds one preview.
const previewTimeout = 30 * time.Second

// FetchSampleData returns the first rows of a table, view or external table for its preview. A table's rows come from tabledata.list, which BigQuery does not bill. Views, materialized views and external tables cannot be listed that way, so they are read with a LIMIT query that carries max_bytes_billed.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || (a.Type != "Table" && a.Type != "View" && a.Type != "ExternalTable") {
		return nil, nil, errors.New("only tables, views and external tables can be previewed")
	}
	dataset, _ := a.Metadata["dataset_id"].(string)
	table, _ := a.Metadata["table_id"].(string)
	if dataset == "" || table == "" {
		return nil, nil, errors.New("the asset does not say which dataset and table it is")
	}
	// A preview runs beside discovery and queries in the same long-running process, so it builds its own config and client and never touches the Source's.
	config, err := parseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	// Only a plain table is read without a query, which the read-only scope does not allow.
	scope := bigquery.Scope
	if listable(a) {
		scope = bigqueryReadOnlyScope
	}
	client, err := newClient(ctx, config, scope)
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to BigQuery: %w", err)
	}
	defer client.Close()

	var it *bigquery.RowIterator
	if listable(a) {
		it = client.Dataset(dataset).Table(table).Read(ctx)
		it.PageInfo().MaxSize = previewRows
	} else {
		it, err = previewQuery(ctx, client, config, dataset, table)
		if err != nil {
			return nil, nil, fmt.Errorf("previewing %s.%s: %w", dataset, table, err)
		}
	}
	columns, rows, err := readPreview(it)
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s.%s: %w", dataset, table, err)
	}
	return columns, rows, nil
}

// listable reports whether tabledata.list can read the asset's rows: only a plain table, not a view, a materialized view (discovered as a table) or an external table.
func listable(a *pluginsdk.Asset) bool {
	if a.Type != "Table" {
		return false
	}
	mv, _ := a.Metadata["materialized_view_query"].(string)
	return mv == ""
}

// previewQuery reads the first rows of a view, materialized view or external table with a query in the dataset's location, capped at max_bytes_billed.
func previewQuery(ctx context.Context, client *bigquery.Client, config *Config, dataset, table string) (*bigquery.RowIterator, error) {
	md, err := client.Dataset(dataset).Metadata(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the dataset's location: %w", err)
	}
	q := client.Query(fmt.Sprintf("SELECT * FROM %s LIMIT %d", quoteTable(config.ProjectID, dataset, table), previewRows))
	q.UseLegacySQL = false
	q.Location = md.Location
	q.MaxBytesBilled = config.MaxBytesBilled
	q.Labels = map[string]string{"marmot": "preview"}
	return q.Read(ctx)
}

// quoteTable names project.dataset.table as one backquoted GoogleSQL path. A backquote or backslash inside a part is escaped, so no name can leave the quotes.
func quoteTable(project, dataset, table string) string {
	escape := strings.NewReplacer(`\`, `\\`, "`", "\\`")
	return "`" + escape.Replace(project+"."+dataset+"."+table) + "`"
}

// readPreview reads up to previewRows rows, converting each value the way data queries do.
func readPreview(it *bigquery.RowIterator) ([]string, [][]any, error) {
	rows := [][]any{}
	for len(rows) < previewRows {
		var row []bigquery.Value
		err := it.Next(&row)
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		values := make([]any, len(row))
		for i, v := range row {
			if i < len(it.Schema) {
				values[i] = convertValue(v, it.Schema[i])
			}
		}
		rows = append(rows, values)
	}
	columns := make([]string, len(it.Schema))
	for i, f := range it.Schema {
		columns[i] = f.Name
	}
	return columns, rows, nil
}
