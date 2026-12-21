package bigquery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegionOf(t *testing.T) {
	for location, want := range map[string]string{"US": "region-us", "EU": "region-eu", "europe-west2": "region-europe-west2"} {
		got, err := regionOf(location)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	for _, bad := range []string{"", "us`; DROP", "eu west"} {
		_, err := regionOf(bad)
		assert.Error(t, err, bad)
	}
}

// The project is backquoted with any quote in it escaped, and the region is one regionOf made.
func TestJobLineageSQLNamesTheRegionalJobsView(t *testing.T) {
	sql := jobLineageSQL("my-project", "region-eu")
	assert.Contains(t, sql, "FROM `my-project`.`region-eu`.INFORMATION_SCHEMA.JOBS, UNNEST(referenced_tables) AS ref")
	assert.Contains(t, sql, "INTERVAL @days DAY")
	assert.Contains(t, sql, "error_result IS NULL")
	assert.Equal(t, "`a\\`b`.`region-us`.INFORMATION_SCHEMA.JOBS", jobsView("a`b", "region-us"))
}

func jobLineageSource() *Source {
	return &Source{config: &Config{ProjectID: "p"}}
}

func datasetAsset(name, location string) pluginsdk.Asset {
	return pluginsdk.Asset{Type: "Dataset", Name: &name, Metadata: map[string]any{"dataset_id": name, "location": location}}
}

func TestDiscoverJobLineageDrawsFeedsBetweenDiscoveredTables(t *testing.T) {
	s := jobLineageSource()
	assets := []pluginsdk.Asset{
		tableAsset(t, s, "Table", "raw", "events", nil, nil),
		tableAsset(t, s, "View", "raw", "events_v", nil, nil),
		tableAsset(t, s, "Table", "marts", "daily", nil, nil),
		tableAsset(t, s, "Table", "eu", "copy", nil, nil),
	}
	datasets := []pluginsdk.Asset{datasetAsset("raw", "US"), datasetAsset("marts", "us"), datasetAsset("eu", "EU")}
	var asked []string
	read := func(_ context.Context, location string) ([]jobPair, error) {
		asked = append(asked, location)
		switch location {
		case "EU":
			return []jobPair{{source: tableRef{"p", "raw", "events"}, target: tableRef{"p", "eu", "copy"}}}, nil
		default:
			return []jobPair{
				{source: tableRef{"p", "raw", "events"}, target: tableRef{"p", "marts", "daily"}},
				{source: tableRef{"p", "raw", "events_v"}, target: tableRef{"p", "marts", "daily"}},
				// Repeated, self-referencing, from another project and into an anonymous result table: all dropped.
				{source: tableRef{"p", "raw", "events"}, target: tableRef{"p", "marts", "daily"}},
				{source: tableRef{"p", "marts", "daily"}, target: tableRef{"p", "marts", "daily"}},
				{source: tableRef{"other", "raw", "events"}, target: tableRef{"p", "marts", "daily"}},
				{source: tableRef{"p", "raw", "events"}, target: tableRef{"p", "_abc123", "anon"}},
			}, nil
		}
	}

	edges, err := s.discoverJobLineage(t.Context(), datasets, assets, read)
	require.NoError(t, err)
	// US and us are one region, queried once as the first dataset spelled it.
	assert.Equal(t, []string{"EU", "US"}, asked)
	got := make([]string, len(edges))
	for i, e := range edges {
		got[i] = e.Source + " -" + e.Type + "-> " + e.Target
	}
	assert.Equal(t, []string{
		"mrn://asset/table/bigquery/p.raw.events -FEEDS-> mrn://asset/table/bigquery/p.eu.copy",
		"mrn://asset/table/bigquery/p.raw.events -FEEDS-> mrn://asset/table/bigquery/p.marts.daily",
		"mrn://asset/view/bigquery/p.raw.events_v -FEEDS-> mrn://asset/table/bigquery/p.marts.daily",
	}, got)
}

// A region whose job history cannot be read fails the run rather than withdrawing the lineage it held.
func TestDiscoverJobLineageFailsOnAnUnreadableRegion(t *testing.T) {
	s := jobLineageSource()
	read := func(context.Context, string) ([]jobPair, error) {
		return nil, errors.New("Access Denied: bigquery.jobs.listAll")
	}
	_, err := s.discoverJobLineage(t.Context(), []pluginsdk.Asset{datasetAsset("raw", "US")}, nil, read)
	require.ErrorContains(t, err, "bigquery.jobs.listAll")
}

// readJobPairs sends the lineage query to the dataset's location with the lookback as a parameter and max_bytes_billed set, and reads its rows.
func TestReadJobPairsOverREST(t *testing.T) {
	f := newFakeBigQuery(t)
	columns := []string{"source_project", "source_dataset", "source_table", "target_project", "target_dataset", "target_table"}
	f.on(http.MethodPost, "/projects/p/queries", http.StatusOK, queryResponse("lineage1", columns, nil, [][]any{
		{"p", "raw", "events", "p", "marts", "daily"},
	}))
	config := &Config{ProjectID: "p", UseDefaultCredentials: true}
	config.ApplyDefaults(pluginsdk.RawConfig{})
	config.JobLineageLookbackDays = 14
	client, err := newClient(t.Context(), config, bigquery.Scope)
	require.NoError(t, err)
	defer client.Close()
	s := &Source{config: config, client: client}

	pairs, err := s.readJobPairs(t.Context(), "EU")
	require.NoError(t, err)
	assert.Equal(t, []jobPair{{source: tableRef{"p", "raw", "events"}, target: tableRef{"p", "marts", "daily"}}}, pairs)

	calls := f.calls(http.MethodPost, "/projects/p/queries")
	require.Len(t, calls, 1)
	var req struct {
		Query           string `json:"query"`
		Location        string `json:"location"`
		MaximumBytes    string `json:"maximumBytesBilled"`
		QueryParameters []struct {
			Name  string `json:"name"`
			Value struct {
				Value string `json:"value"`
			} `json:"parameterValue"`
		} `json:"queryParameters"`
		Labels map[string]string `json:"labels"`
	}
	require.NoError(t, json.Unmarshal(calls[0].body, &req))
	assert.True(t, strings.Contains(req.Query, "`p`.`region-eu`.INFORMATION_SCHEMA.JOBS"), req.Query)
	assert.Equal(t, "EU", req.Location)
	assert.Equal(t, "10737418240", req.MaximumBytes)
	require.Len(t, req.QueryParameters, 1)
	assert.Equal(t, "days", req.QueryParameters[0].Name)
	assert.Equal(t, "14", req.QueryParameters[0].Value.Value)
	assert.Equal(t, "lineage", req.Labels["marmot"])
}

// Job lineage is off by default, so a pipeline with only roles/bigquery.metadataViewer keeps working, and its lookback defaults to a week.
func TestJobLineageDefaults(t *testing.T) {
	c := &Config{}
	c.ApplyDefaults(pluginsdk.RawConfig{})
	assert.False(t, c.IncludeJobLineage)
	assert.Equal(t, 7, c.JobLineageLookbackDays)
	assert.Equal(t, int64(defaultMaxBytesBilled), c.MaxBytesBilled)
}
