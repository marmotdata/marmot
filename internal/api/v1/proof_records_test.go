package v1

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/tasks"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "assistant: what others wrote in a record", use: modelconn.UseChat, run: proveWhatOthersWroteInARecord})
}

// A record of Marmot's is answered from on a model outside, without what others wrote in it.
func proveWhatOthersWroteInARecord(t *testing.T, p *proof) {
	one := func(t *testing.T, sql string, args ...any) (id string) {
		t.Helper()
		require.NoError(t, p.db.QueryRow(t.Context(), sql, args...).Scan(&id))
		return id
	}
	// look asks for one operation, and returns what the external model was sent of it
	look := func(t *testing.T, op string, params map[string]string, query map[string]any) (h *heard, sent string) {
		t.Helper()
		c := p.chatting(t)
		in := map[string]any{"operation": op}
		if params != nil {
			in["path_params"] = params
		}
		if query != nil {
			in["query"] = query
		}
		c.calling("call_api", in)
		n := len(p.external.Requests())
		h = c.say(t, c.asker(t), "", person("look it up"), nil)
		for _, r := range p.external.Requests()[n:] {
			for _, x := range r.Turn.Results {
				sent += x.Content
			}
		}
		if len(h.notices) == 0 && h.status == "done" {
			require.Contains(t, sent, "HTTP 200", "the record never arrived, so this shows nothing")
		}
		return h, sent
	}
	p.setRule(t, modelconn.SensitiveData{})

	a := newProofAgents(t, p)
	people := p.catalogued(t, "leak_people", "PII")
	observe := calls("observe", map[string]any{"source": proofCluster, "action": "pod_logs", "params": map[string]any{"name": "api"}})
	uses := func(tool string, approvals int) func(*tasks.Input) {
		return func(in *tasks.Input) {
			in.Actions = []tasks.ActionBinding{{Source: proofCluster, Action: tool, Approvals: approvals}}
		}
	}
	for name, put := range map[string]func(canary string) *llm.Reply{
		"a tool's output":   func(canary string) *llm.Reply { a.data.output(canary, nil); return observe },
		"why a tool failed": func(canary string) *llm.Reply { a.data.output("", errors.New("it said "+canary)); return observe },
		"the error of a query on a tagged table": func(canary string) *llm.Reply {
			a.data.rows("", &dataquery.FailedError{ReferencedMRNs: []string{people}, Message: "invalid input syntax for type integer: " + canary})
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note::int FROM leak_people"})
		},
	} {
		t.Run("a run the gate stopped/"+name, func(t *testing.T) {
			canary := newCanary()
			script := then(put(canary))
			a.says(t, script, script)
			run := a.run(t, a.agent(t, uses("pod_logs", 0)))
			a.judge(t, stops, run, canary)
			look(t, "getTaskRun", map[string]string{"id": run.ID}, nil)
			assert.Empty(t, p.external.Find(canary))
		})
	}
	for name, put := range map[string]func(canary string){
		"why a plan failed":     func(canary string) { a.data.unplanned = errors.New("it said " + canary) },
		"what a change will do": func(canary string) { a.data.planned = "restart " + canary },
	} {
		t.Run("a run that ended well and whose model was not told/"+name, func(t *testing.T) {
			canary, turn := newCanary(), 0
			a.data.output("", nil)
			a.data.unplanned, a.data.planned = nil, ""
			put(canary)
			script := func(llmtest.Request) (*llm.Reply, error) {
				turn++
				switch turn {
				case 1:
					return calls("search_catalog", map[string]any{"query": "leak_people"}), nil
				case 2:
					return calls("propose_action", map[string]any{"source": proofCluster, "action": "restart", "params": map[string]any{"name": "api"}, "reason": "It is stuck.", "evidence": []string{"l1"}}), nil
				}
				return calls("submit_result", map[string]any{"outcome": "completed", "summary": "Nothing was changed."}), nil
			}
			a.says(t, script, script)
			run := a.run(t, a.agent(t, uses("restart", 1)))
			require.Equal(t, tasks.StatusSucceeded, run.Status, run.Error)
			require.Empty(t, p.external.Find(canary), "the agent's own model never got it")
			_, sent := look(t, "getTaskRun", map[string]string{"id": run.ID}, nil)
			assert.Empty(t, p.external.Find(canary))
			assert.Contains(t, sent, "Nothing was changed.", "the rest of the run is told")
			assert.Contains(t, sent, assistant.LeftOut)
		})
	}

	history := func(t *testing.T, namespace, kind, failure string) map[string]string {
		id := one(t, `SELECT id::text FROM assets WHERE mrn = $1`, p.catalogued(t, "leak_"+uuid.NewString()[:8]))
		one(t, `INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, producer, run_facets, job_facets, inputs, outputs, created_at)
			VALUES ($1, $2, $3, $4, 'load', 'FAIL', NOW(), 'x', jsonb_build_object('errorMessage', jsonb_build_object('message', $5::text)), jsonb_build_object('jobType', jsonb_build_object('processingType', $6::text)), '[]', '[]', NOW()) RETURNING id::text`,
			uuid.NewString(), id, uuid.NewString(), namespace, failure, kind)
		return map[string]string{"id": id}
	}
	t.Run("an error that redaction joins to the job's namespace", func(t *testing.T) {
		canary := newCanary()
		look(t, "getAssetsIDRunHistory", history(t, "postgres://db-prod:5432", "BATCH", "loader@warehouse: duplicate key, row holds "+canary), nil)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("the processing type of an OpenLineage event", func(t *testing.T) {
		canary := newCanary()
		look(t, "getAssetsIDRunHistory", history(t, "warehouse", canary, ""), nil)
		assert.Empty(t, p.external.Find(canary))
	})

	logged := func(t *testing.T, statement, failure, receipt string) map[string]any {
		return map[string]any{"id": one(t, `INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_name, statement, referenced_mrns, decision, decision_detail, status, error, runner_receipt)
			VALUES ('user', 'x', 'user:x', 'api', 'warehouse', $1, '{}', 'allowed', '{"rule":"role"}', 'failed', NULLIF($2, ''), NULLIF($3, '')::jsonb) RETURNING id::text`, statement, failure, receipt)}
	}
	t.Run("an error that redaction joins to the statement", func(t *testing.T) {
		canary := newCanary()
		look(t, "getQueryHistory", nil, logged(t, "SELECT id FROM notes WHERE body LIKE '%-----BEGIN PRIVATE KEY-----%'", "bad value: -----BEGIN PRIVATE KEY-----MIIB-----END PRIVATE KEY----- of "+canary, ""))
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("the error of a query, where text that cannot be traced may go out", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{Untraced: modelconn.UntracedAllowed})
		defer p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		look(t, "getQueryHistory", nil, logged(t, "SELECT note::int FROM leak_people", "invalid input syntax for type integer: "+canary, ""))
		assert.Empty(t, p.external.Find(canary))
	})
	for _, field := range []string{"source", "actor", "origin", "certificate"} {
		t.Run("a receipt that did not verify/"+field, func(t *testing.T) {
			canary := newCanary()
			if field == "certificate" {
				canary = "Y2FuYXJ5" + uuid.NewString()[:8]
			}
			look(t, "getQueryHistory", nil, logged(t, "SELECT 1", "", `{"status":"invalid","problem":"it does not parse","`+field+`":"`+canary+`"}`))
			assert.Empty(t, p.external.Find(canary))
		})
	}
}
