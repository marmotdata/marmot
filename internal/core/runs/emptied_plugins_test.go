package runs

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// keepTheLast are the plugins that send one asset inside another but don't say that they name what they could not read. So when the last thing in a container is deleted at the source, Marmot keeps it with a warning. One leaves this list when it fails a run, or names the part, wherever it can't read something.
var keepTheLast = strings.Fields(`
airbyte airflow airtable alation amplitude amundsen argo athena atlan atlas azuredatafactory azuredevops bigtable census clickhouse cockroachdb coda
couchbase dagster databricks datadog dataform datahub dataplex dbtcloud discord doris dremio elasticsearch entraid eventhubs fabric figma firebase
fivetran flink ga4 gitea github glue gluepipeline googleworkspace grafana gravitino guru hightouch hive iceberg iglu jenkins kafkaconnect kestra
keycloak ldap lightdash mariadb marquez mattermost metabase mixpanel mongodb mssql mysql neo4j nifi notion openmetadata opensearch oracle postgresql
posthog powerbi prefect presto pulsar rabbitmq redash redshift risingwave rocketchat servicebus servicenow sftp slack snowflake spanner starrocks
stripe superset tableau temporal timescale trino unitycatalog vanta wikijs zendesk zulip
`)

var (
	featuresOf    = regexp.MustCompile(`Features:\s*\[\]string\{([^}]*)\}`)
	sendsContains = regexp.MustCompile(`"CONTAINS"`)
)

// TestTheLastThingInAContainerGoesByWhatEachPluginSays reads the features of every plugin in the tree and runs a container that loses the last thing in it through a run of each.
func TestTheLastThingInAContainerGoesByWhatEachPluginSays(t *testing.T) {
	mods, err := filepath.Glob("../../../plugins/*/go.mod")
	require.NoError(t, err)
	require.NotEmpty(t, mods)
	env := newNotReadEnv(t)
	var keep []string
	for _, mod := range mods {
		name := filepath.Base(filepath.Dir(mod))
		var features []string
		contains := false
		require.NoError(t, filepath.WalkDir(filepath.Dir(mod), func(path string, _ os.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path) //nolint:gosec // G122: a file of this repository
			if m := featuresOf.FindSubmatch(source); m != nil {
				for _, f := range strings.Split(string(m[1]), ",") {
					features = append(features, strings.Trim(strings.TrimSpace(f), `"`))
				}
			}
			contains = contains || sendsContains.Match(source)
			return err
		}))
		says := plugin.SaysNotRead(pluginsdk.Meta{Features: features})
		if contains && !says {
			keep = append(keep, name)
		}
		t.Run(name, func(t *testing.T) {
			e := *env
			e.pipeline = "emptied " + name
			ctx := context.Background()
			if says {
				ctx = ReadInFull(ctx)
			}
			send := func(h harvest) *ProcessAssetsResponse {
				run, err := e.service.StartRunAs(ctx, e.pipeline, name, "tester", e.owner, plugin.RawPluginConfig{})
				require.NoError(t, err)
				response, err := e.service.ProcessEntities(ctx, run.RunID, h.assets, h.edges, nil, nil, nil, e.pipeline, name)
				require.NoError(t, err)
				require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
				return response
			}
			book, page := labMRN("book", name), labMRN("page", name)
			send(harvest{assets: []CreateAssetInput{lab("book", name), lab("page", name)}, edges: []LineageInput{edge("CONTAINS", book, page)}})
			require.True(t, e.has(t, page))
			response := send(harvest{assets: []CreateAssetInput{lab("book", name)}})
			assert.True(t, e.has(t, book))
			assert.Equal(t, !says, e.has(t, page))
			assert.Equal(t, !says, len(response.Warnings) == 1, "%v", response.Warnings)
		})
	}
	assert.Equal(t, keepTheLast, keep)
}
