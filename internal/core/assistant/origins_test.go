package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func classOf(t *testing.T, o sensitivity.Origin) sensitivity.Class {
	t.Helper()
	return withoutLookup.Classify(t.Context(), o).Class
}

func TestALabelIsReadBackAsItWasStored(t *testing.T) {
	for _, o := range []sensitivity.Origin{
		byMarmot, byPerson, ofCatalog, untracedOrigin,
		{Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/a"}, Source: "warehouse", Statement: "SELECT 1", Columns: []string{"a"}},
		{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://decision/marmot/a"}},
		{Kind: sensitivity.Record, Fields: []string{"email"}},
		derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people"}),
	} {
		raw, err := json.Marshal(label(o))
		require.NoError(t, err)
		var back label
		require.NoError(t, json.Unmarshal(raw, &back))
		assert.Equal(t, o, sensitivity.Origin(back), string(raw))
	}
	for _, raw := range []string{`{}`, `{"kind":""}`, `{"kind":"of a later release"}`} {
		var back label
		require.NoError(t, json.Unmarshal([]byte(raw), &back))
		assert.Equal(t, sensitivity.Untraced, back.Kind, raw)
	}
}

func TestATextMadeOfSeveralIsAsSensitiveAsTheWorst(t *testing.T) {
	entry := sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://decision/marmot/a"}}
	other := sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://decision/marmot/b"}}
	rows := sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/a"}}

	assert.Equal(t, sensitivity.Clean, classOf(t, together(t.Context(), byMarmot, ofCatalog, byPerson)))
	assert.NotEqual(t, sensitivity.Clean, classOf(t, together(t.Context(), ofCatalog, untracedOrigin)))
	assert.Equal(t, sensitivity.Sensitive, classOf(t, together(t.Context(), ofCatalog, derived(sensitivity.Held{Class: sensitivity.Sensitive}))))

	// What only the catalogue can judge keeps its MRNs for the gate
	assert.Equal(t, entry, together(t.Context(), ofCatalog, entry))
	assert.Equal(t, []string{entry.MRNs[0], other.MRNs[0]}, together(t.Context(), entry, other).MRNs)
	assert.Len(t, entry.MRNs, 1, "the first is not changed")

	// and beside anything else it counts as sensitive, since nothing looks it up
	assert.Equal(t, sensitivity.Sensitive, classOf(t, together(t.Context(), entry, rows)))
	assert.Equal(t, sensitivity.Sensitive, classOf(t, together(t.Context(), entry, untracedOrigin)))
}

type queryLog struct {
	list  []*dataquery.Query
	err   error
	asked dataquery.QueryFilter
}

func (l *queryLog) ListQueries(_ context.Context, f dataquery.QueryFilter) ([]*dataquery.Query, int, error) {
	l.asked = f
	return l.list, len(l.list), l.err
}

func TestAQuerysOriginIsWhatTheLogSaysItRead(t *testing.T) {
	const statement, mrn = "SELECT name FROM people", "mrn://table/postgresql/people"
	log := &queryLog{list: []*dataquery.Query{{Statement: "SELECT 1", ReferencedMRNs: []string{"mrn://table/postgresql/other"}}, {Statement: statement + "\n", ReferencedMRNs: []string{mrn}}}}
	s := &Service{}
	c := Caller{UserID: "alice"}
	ask := func(isErr bool) sensitivity.Origin {
		return s.queryOrigin(t.Context(), c, "warehouse", statement, []string{"name"}, isErr)
	}

	assert.Empty(t, ask(false).MRNs, "with no log nothing says what it read")
	s.SetQueryLog(log)
	got := ask(false)
	assert.Equal(t, sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{mrn}, Source: "warehouse", Statement: statement, Columns: []string{"name"}}, got)
	assert.Equal(t, "alice", log.asked.PrincipalID)
	assert.Equal(t, "warehouse", log.asked.SourceName)
	assert.Equal(t, got, ask(true), "what a source says of a failure can quote what it read")

	log.list[1].Status = dataquery.StatusDenied
	assert.Equal(t, ofCatalog, ask(true))
	assert.Equal(t, sensitivity.Rows, ask(false).Kind)

	log.list = log.list[:1]
	assert.Empty(t, ask(false).MRNs)
	assert.Equal(t, sensitivity.Rows, ask(false).Kind, "rows nothing recorded are not clean")
	assert.Equal(t, byMarmot, ask(true), "it never got as far as the log")

	log.err = errors.New("no connection")
	assert.Empty(t, ask(true).MRNs)
	assert.Equal(t, sensitivity.Rows, ask(true).Kind)
}

func TestAnAnswerFromTheAPIIsJudgedByItsRouteAndFields(t *testing.T) {
	s := &Service{}
	for name, tc := range map[string]struct {
		op, path, body string
		status         int
		want           sensitivity.Class
	}{
		"an asset":                       {"/api/v1/assets/{id}", "/api/v1/assets/a1", `{"name":"orders"}`, 200, sensitivity.Clean},
		"a list with only plain fields":  {"/api/v1/runs", "/api/v1/runs", `{"runs":[{"id":"r1","status":"completed"}]}`, 200, sensitivity.Clean},
		"a run that says why it failed":  {"/api/v1/runs/{id}", "/api/v1/runs/r1", `{"id":"r1","error_message":"no such user: canary"}`, 200, sensitivity.UntracedText},
		"what is not JSON":               {"/api/v1/runs/{id}", "/api/v1/runs/r1", `canary`, 200, sensitivity.UntracedText},
		"someone's address":              {"/api/v1/users/me", "/api/v1/users/me", `{"name":"Alice","email":"alice@example.com"}`, 200, sensitivity.Sensitive},
		"nothing":                        {"/api/v1/assets/{id}", "/api/v1/assets/a1", ``, 204, sensitivity.Clean},
		"a limit on tokens is no secret": {"/api/v1/tasks/overview", "/api/v1/tasks/overview", `{"max_tokens":1000}`, 200, sensitivity.Clean},
	} {
		t.Run(name, func(t *testing.T) {
			got := s.apiOrigin(t.Context(), nil, &Operation{Path: tc.op}, tc.path, &apiResult{Status: tc.status, Body: []byte(tc.body)})
			assert.Equal(t, tc.want, classOf(t, got), "%+v", got)
		})
	}
}

func TestATitleAModelMayNotHaveIsLeftOutOfItsRecapOnly(t *testing.T) {
	waiting := recap{text: "- Post canary", from: untracedOrigin, plain: "- " + unnamed}
	turn := []modelconn.Piece{{Text: "still waits: ", From: byMarmot}, {Text: waiting.text, From: waiting.from}, {Text: "and now?", From: byPerson}}
	got, ok := withoutTitles(t.Context(), turn, []recap{{}, waiting})
	require.True(t, ok)
	assert.NotContains(t, joined(got), "canary")
	assert.Contains(t, joined(got), "and now?")
	assert.Contains(t, joined(turn), "canary", "the turn itself is not changed")

	_, ok = withoutTitles(t.Context(), got, []recap{waiting})
	assert.False(t, ok, "it helps once")
	_, ok = withoutTitles(t.Context(), []modelconn.Piece{{Text: "canary"}}, []recap{waiting})
	assert.False(t, ok, "nothing but a recap is changed")
}

// Whatever a turn holds, each piece says where it came from: what is Marmot's, the person's and anyone else's is never one piece.
func TestEveryPieceOfATurnHasItsOwnLabel(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}})),
		answer("It holds orders."))
	said := []modelconn.Piece{{Text: "Sam wrote canary-other"}, {Text: "What is canary-mine?", From: byPerson}}
	page := &PageContext{Path: "/query", Kind: "query editor", Detail: "SELECT canary_page", Thread: &Thread{Text: "Kim: canary-thread", Read: 1, Until: "1"}}
	e := &events{}
	require.NoError(t, h.svc.SendPieces(t.Context(), h.alice, "", said, page, e))

	require.Len(t, h.models.opened, 1)
	s := h.models.opened[0]
	for _, p := range s.Opening.System {
		assert.Equal(t, byMarmot, p.From)
	}
	require.Len(t, s.Said, 2)
	of := func(marker string) sensitivity.Kind {
		found := []sensitivity.Kind{}
		for _, p := range s.Said[0].Text {
			if strings.Contains(p.Text, marker) {
				found = append(found, p.From.Kind)
			}
		}
		require.Len(t, found, 1, marker)
		return found[0]
	}
	assert.Equal(t, sensitivity.Person, of("canary-mine"))
	assert.Equal(t, sensitivity.Untraced, of("canary-other"))
	assert.Equal(t, sensitivity.Untraced, of("canary_page"))
	assert.Equal(t, sensitivity.Untraced, of("canary-thread"))
	require.Len(t, s.Said[1].Results, 1)
	assert.Equal(t, sensitivity.Clean, classOf(t, s.Said[1].Results[0].From))

	// What others wrote reaches the model as data, and is no part of the message the person sees as theirs
	tag := "<" + llm.DataTag(h.nonce(t, conversationID(t, e))) + ">"
	assert.Contains(t, joined(s.Said[0].Text), tag+"\nSam wrote canary-other")
	d, err := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
	require.NoError(t, err)
	assert.NotContains(t, string(d.Messages[0].Body), "canary-other")
}

func (h *harness) nonce(t *testing.T, id string) string {
	t.Helper()
	var out string
	require.NoError(t, h.svc.store.db.QueryRow(t.Context(), `SELECT nonce FROM assistant_conversations WHERE id = $1`, id).Scan(&out))
	return out
}
