package dataquery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// askOnceTimeout bounds the statement QueryWarning asks, so that a slow engine costs a connection test little.
const askOnceTimeout = 10 * time.Second

// harmless is a statement for each plugin that reads no table and costs nothing where bytes read are billed. A plugin that is not here, such as one whose language has no constants, is not asked, nor are Databricks and Dremio, where it would start a warehouse or an engine that reading the catalog leaves asleep.
var harmless = map[string]string{
	"postgresql": "SELECT 1", "timescale": "SELECT 1", "cockroachdb": "SELECT 1", "redshift": "SELECT 1", "risingwave": "SELECT 1", "trino": "SELECT 1",
	"mysql": "SELECT 1", "mariadb": "SELECT 1", "clickhouse": "SELECT 1", "mssql": "SELECT 1", "sqlite": "SELECT 1", "duckdb": "SELECT 1",
	"bigquery": "SELECT 1", "snowflake": "SELECT 1", "spanner": "SELECT 1",
	"oracle": "SELECT 1 FROM dual", "neo4j": "RETURN 1",
}

// QueryWarning asks a source one harmless thing the way its queries are asked, and says in a sentence why they would fail, or "" when they work or nothing certain was learned. A source can be read and still not answer, as when its queries run in a database that does not exist. redact takes the secrets out of what the source said.
func QueryWarning(ctx context.Context, runner QueryRunner, pluginID string, config map[string]any, spec []pluginsdk.ConfigField, redact func(string) string) string {
	statement := harmless[pluginID]
	if statement == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, askOnceTimeout)
	defer cancel()
	stream, err := runner.ExecuteQuery(ctx, pluginID, config, pluginsdk.QueryRequest{Statement: statement, MaxRows: 1, Identity: "marmot"})
	if err == nil {
		_, err = readRows(stream, 1, nil)
		_ = stream.Close()
	}
	// An engine that is only slow, such as a warehouse that is waking up, is no sign that queries fail
	if err == nil || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded {
		return ""
	}
	// Redacted before the spaces are tidied, which would hide a secret that has some from the redaction
	said := strings.TrimRight(strings.Join(strings.Fields(redact(pluginMessage(err))), " "), ".")
	if field := querySetting(said, config, spec); field != "" {
		return fmt.Sprintf("The source can be read, but a query to it failed just now, so check %s: %s.", field, said)
	}
	return fmt.Sprintf("The source can be read, but a query to it failed just now: %s.", said)
}

// querySetting is the label of the setting only queries use whose value the message names, or "" when it names none. Only in quotes is it certain to be the value, since a server's address or a plain word can hold the name of a database too.
func querySetting(message string, config map[string]any, spec []pluginsdk.ConfigField) string {
	for _, f := range spec {
		value := configString(config, f.Name)
		if strings.HasPrefix(f.Name, "query_") && !f.Sensitive && value != "" && (strings.Contains(message, `"`+value+`"`) || strings.Contains(message, "'"+value+"'")) {
			return f.Label
		}
	}
	return ""
}
