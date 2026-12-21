package bigquery

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/api/iterator"
)

// defaultJobLineageLookbackDays is how many days of job history job lineage reads unless the config says otherwise.
const defaultJobLineageLookbackDays = 7

// tableRef is a table by project, dataset and table id, as job history names it.
type tableRef struct{ project, dataset, table string }

func (r tableRef) String() string { return r.project + "." + r.dataset + "." + r.table }

// jobPair is one table a query job read and the table it wrote.
type jobPair struct{ source, target tableRef }

// jobPairReader reads the distinct read-to-write pairs of the query jobs that succeeded in one region over the lookback.
type jobPairReader func(ctx context.Context, location string) ([]jobPair, error)

// regionPattern is what a BigQuery location looks like once lower-cased, such as us, eu or europe-west2.
var regionPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// regionOf names the INFORMATION_SCHEMA region qualifier for a dataset location, such as region-us for US.
func regionOf(location string) (string, error) {
	l := strings.ToLower(location)
	if !regionPattern.MatchString(l) {
		return "", fmt.Errorf("location %q is not a BigQuery region", location)
	}
	return "region-" + l, nil
}

// jobsView names a project's INFORMATION_SCHEMA.JOBS view in one region. The project is backquoted with its quotes escaped, and region comes from regionOf, which admits only letters, digits and dashes.
func jobsView(project, region string) string {
	escape := strings.NewReplacer(`\`, `\\`, "`", "\\`")
	return "`" + escape.Replace(project) + "`.`" + region + "`.INFORMATION_SCHEMA.JOBS"
}

// jobLineageSQL reads, for one region of the project, the distinct pairs of a table a successful query job read and the table it wrote. Anonymous result tables live in hidden datasets that discovery never sees, so their pairs drop out when the pairs are matched to discovered assets.
func jobLineageSQL(project, region string) string {
	return "SELECT DISTINCT ref.project_id AS source_project, ref.dataset_id AS source_dataset, ref.table_id AS source_table, " +
		"destination_table.project_id AS target_project, destination_table.dataset_id AS target_dataset, destination_table.table_id AS target_table " +
		"FROM " + jobsView(project, region) + ", UNNEST(referenced_tables) AS ref " +
		"WHERE creation_time >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL @days DAY) " +
		"AND job_type = 'QUERY' AND state = 'DONE' AND error_result IS NULL AND destination_table.table_id IS NOT NULL " +
		"ORDER BY 1, 2, 3, 4, 5, 6"
}

// readJobPairs runs jobLineageSQL in one location, capped at max_bytes_billed.
func (s *Source) readJobPairs(ctx context.Context, location string) ([]jobPair, error) {
	region, err := regionOf(location)
	if err != nil {
		return nil, err
	}
	q := s.client.Query(jobLineageSQL(s.config.ProjectID, region))
	q.UseLegacySQL = false
	q.Location = location
	q.MaxBytesBilled = s.config.MaxBytesBilled
	q.Labels = map[string]string{"marmot": "lineage"}
	q.Parameters = []bigquery.QueryParameter{{Name: "days", Value: int64(s.config.JobLineageLookbackDays)}}
	it, err := q.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("querying %s INFORMATION_SCHEMA.JOBS: %w", region, err)
	}
	var pairs []jobPair
	for {
		var row struct {
			SourceProject string `bigquery:"source_project"`
			SourceDataset string `bigquery:"source_dataset"`
			SourceTable   string `bigquery:"source_table"`
			TargetProject string `bigquery:"target_project"`
			TargetDataset string `bigquery:"target_dataset"`
			TargetTable   string `bigquery:"target_table"`
		}
		err := it.Next(&row)
		if err == iterator.Done {
			return pairs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s INFORMATION_SCHEMA.JOBS: %w", region, err)
		}
		pairs = append(pairs, jobPair{
			source: tableRef{row.SourceProject, row.SourceDataset, row.SourceTable},
			target: tableRef{row.TargetProject, row.TargetDataset, row.TargetTable},
		})
	}
}

// discoverJobLineage reads job history in every location a discovered dataset lives in and returns a FEEDS edge from each discovered table or view a job read to the discovered table it wrote. A pair with either end outside what this run discovered is left out, and a region whose history cannot be read fails the run, so lineage is never half-withdrawn.
func (s *Source) discoverJobLineage(ctx context.Context, datasets, assets []pluginsdk.Asset, read jobPairReader) ([]pluginsdk.LineageEdge, error) {
	// One query per region: US and us are the same region, so locations are keyed lower-cased and queried as the first dataset spelled them.
	locations := map[string]string{}
	for _, d := range datasets {
		if l, _ := d.Metadata["location"].(string); l != "" {
			if _, ok := locations[strings.ToLower(l)]; !ok {
				locations[strings.ToLower(l)] = l
			}
		}
	}
	index := map[tableRef]string{}
	for i := range assets {
		a := &assets[i]
		dt, ok := datasetTableOf(a)
		if !ok || a.MRN == nil {
			continue
		}
		index[tableRef{s.config.ProjectID, dt.dataset, dt.table}] = *a.MRN
	}

	sorted := make([]string, 0, len(locations))
	for l := range locations {
		sorted = append(sorted, l)
	}
	sort.Strings(sorted)

	var edges []pluginsdk.LineageEdge
	seen := map[[2]string]bool{}
	for _, key := range sorted {
		pairs, err := read(ctx, locations[key])
		if err != nil {
			return nil, err
		}
		for _, p := range pairs {
			source, target := index[p.source], index[p.target]
			if source == "" || target == "" || source == target || seen[[2]string{source, target}] {
				continue
			}
			seen[[2]string{source, target}] = true
			edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: "FEEDS"})
		}
	}
	return edges, nil
}
