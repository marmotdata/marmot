package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// outsideOnly is a Models whose one model may have only what is clean.
type outsideOnly struct{ *connected }

func (outsideOnly) MayHave(_ context.Context, _ string, h sensitivity.Held) bool {
	return h.Class == sensitivity.Clean
}

func TestWhatOthersWroteIsLeftOutOfARecord(t *testing.T) {
	const (
		history = "/api/v1/query/history"
		jobs    = "/api/v1/assets/run-history/{id}"
		run     = "7c1f2a50-0c39-4f0e-9d7b-0f6f1d6f1a11"
	)
	key := strings.Repeat("-", 5)
	for name, tc := range map[string]struct {
		op, body string
		// left is what stays, and names the fields that went
		left, names string
		holds       sensitivity.Class
	}{
		"why a query failed, also in its receipt": {
			history, `{"queries":[{"statement":"SELECT 1 -- ann@example.com","credential":"session","error":"no \"canary\" here","runner_receipt":{"error":"canary","signed":"canary","status":"verified","source":"shop"}}]}`,
			`"source":"shop"`, "error, signed", sensitivity.Sensitive,
		},
		"a receipt that did not verify": {history, `{"queries":[{"statement":"SELECT 1","runner_receipt":{"status":"invalid","problem":"it does not parse","source":"canary","actor":"canary","certificate":"canary"}}]}`, `"runner_receipt":{"status":"invalid"}`, "runner_receipt", sensitivity.Sensitive},
		"an error that redaction joins to the statement": {
			history, `{"queries":[{"statement":"SELECT '` + key + `BEGIN PRIVATE KEY` + key + `'","error":"` + key + `BEGIN PRIVATE KEY` + key + `MIIB` + key + `END PRIVATE KEY` + key + ` of canary"}]}`,
			`SELECT `, "error", sensitivity.Sensitive,
		},
		"what an OpenLineage event said": {
			jobs, `{"run_history":[{"id":"canary","run_id":"canary","job_name":"canary","job_namespace":"postgres://canary:5432","type":"canary","status":"FAIL","error_message":"loader@warehouse: canary","duration_ms":12345678901234567}]}`,
			`"duration_ms":12345678901234567,"status":"FAIL"`, "error_message, id, job_name, job_namespace, run_id, type", sensitivity.UntracedText,
		},
	} {
		t.Run(name, func(t *testing.T) {
			op, res := &Operation{Path: tc.op}, &apiResult{Status: 200, Body: []byte(tc.body)}
			ask := func(m Models) (string, sensitivity.Origin) {
				text, from := (&Service{models: m}).record(t.Context(), modelconn.Connection{ID: "c"}, nil, op, tc.op, res)
				return llm.WrapData("n1", text), from
			}
			text, from := ask(outsideOnly{})
			assert.NotContains(t, text, "canary")
			assert.Contains(t, text, tc.left)
			assert.Contains(t, text, LeftOut+": "+tc.names+"\n</data-n1>", "the model knows what is missing")
			if plain, rest, ok := without(text, from); ok {
				text, from = plain, rest
			}
			assert.NotContains(t, text, "ann@")
			assert.Equal(t, sensitivity.Clean, classOf(t, from))

			whole, from := ask(&connected{})
			assert.Contains(t, whole, "canary")
			assert.Equal(t, tc.holds, classOf(t, from), "one that may have it is given it with where it came from")
		})
	}
	for name, body := range map[string]string{
		history: `{"queries":[{"statement":"SELECT 1","credential":"session","runner_receipt":{"status":"missing","problem":"the serving plugin sent no receipt"}}]}`,
		jobs:    `{"run_history":[{"id":"` + run + `","run_id":"` + run + `","job_name":"","type":"BATCH","status":"COMPLETE"}]}`,
	} {
		require.True(t, json.Valid([]byte(body)))
		text, from := (&Service{models: outsideOnly{}}).record(t.Context(), modelconn.Connection{}, nil, &Operation{Path: name}, name, &apiResult{Status: 200, Body: []byte(body)})
		assert.Contains(t, text, body, "Marmot wrote all of it")
		assert.Equal(t, sensitivity.Clean, classOf(t, from))
	}
}
