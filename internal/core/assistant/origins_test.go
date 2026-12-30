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
		withLooks(sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/a"}, Statement: "SELECT 1"},
			sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/b"}, Statement: "SELECT 2", Columns: []string{"b"}}),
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
	looked := withLooks(rows, rows)
	assert.Equal(t, looked, together(t.Context(), ofCatalog, looked))
	assert.False(t, clean(t.Context(), withLooks(byMarmot, rows)))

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

	said := "invalid input syntax for type integer: canary"
	log.list[1].Error = &said
	assert.Equal(t, sensitivity.Sensitive, classOf(t, ask(true)), "what a source says while planning can quote a value")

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
		"a table with its owner's email": {"/api/v1/assets/{id}", "/api/v1/assets/a1", `{"name":"orders","owner":"ann@example.com"}`, 200, sensitivity.Sensitive},
		"what a plugin says it will do":  {"/api/v1/runs/{id}", "/api/v1/runs/r1", `{"id":"r1","plan":{"summary":"canary"}}`, 200, sensitivity.UntracedText},
		"a job's log":                    {"/api/v1/ingestion/runs/{id}", "/api/v1/ingestion/runs/r1", `{"id":"r1","log":"canary"}`, 200, sensitivity.UntracedText},
		"whether to change a password":   {"/api/v1/users/me", "/api/v1/users/me", `{"name":"Alice","must_change_password":false}`, 200, sensitivity.Clean},
		"a page about nothing we know":   {"/api/v1/docs/pages/{pageId}", "/api/v1/docs/pages/p1", `{"content":"canary"}`, 200, sensitivity.UntracedText},
		"nothing":                        {"/api/v1/assets/{id}", "/api/v1/assets/a1", ``, 204, sensitivity.Clean},
		"a limit on tokens is no secret": {"/api/v1/tasks/overview", "/api/v1/tasks/overview", `{"max_tokens":1000}`, 200, sensitivity.Clean},
	} {
		t.Run(name, func(t *testing.T) {
			got := s.apiOrigin(t.Context(), nil, &Operation{Path: tc.op}, tc.path, &apiResult{Status: tc.status, Body: []byte(tc.body)})
			assert.Equal(t, tc.want, classOf(t, got), "%+v", got)
		})
	}
}

func TestADocumentQuotedInASearchIsJudgedByItsAsset(t *testing.T) {
	origin := func(results string) sensitivity.Origin {
		return (&Service{}).apiOrigin(t.Context(), nil, &Operation{Path: "/api/v1/search"}, "/api/v1/search?q=loyalty", &apiResult{Status: 200, Body: []byte(`{"results":[` + results + `]}`)})
	}
	const plain = `{"name":"orders","metadata":{"mrn":"mrn://asset/table/pg/orders"}}`
	const quoted = `{"name":"Issue 7","metadata":{"mrn":"mrn://asset/issue/github/7"},"matched_passage":{"text":"canary"}}`
	assert.Equal(t, sensitivity.Clean, classOf(t, origin(plain)))
	assert.Equal(t, sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://asset/issue/github/7"}}, origin(plain+","+quoted))
	assert.Equal(t, sensitivity.UntracedText, sensitivity.NewClassifier(nil).Classify(t.Context(), origin(`{"matched_passage":{"text":"canary"}}`)).Class)
}

// The title of a knowledge entry in an answer is judged as the entry is.
func TestAnEntryNamedInAnAnswerIsJudgedAsTheEntry(t *testing.T) {
	const secret = "mrn://asset/decision/marmot/pay"
	tr := &transport{api: &fakeAPI{get: map[string]string{"/api/v1/assets/e1": `{"id":"e1","mrn":"` + secret + `"}`}}, token: "t"}
	of := func(things string) sensitivity.Origin {
		return (&Service{}).apiOrigin(t.Context(), tr, &Operation{Path: "/api/v1/answers"}, "/api/v1/answers?question=what&about=x", &apiResult{Status: 200, Body: []byte(`{"about":[{"id":"a1","name":"orders","type":"Table"}],"lists":[{"code":"needs","things":[` + things + `]}]}`)})
	}
	assert.Equal(t, sensitivity.Clean, classOf(t, of("")))
	assert.Equal(t, sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{secret}}, of(`{"id":"e1","name":"canary","type":"Decision"}`))
	assert.NotEqual(t, sensitivity.Clean, classOf(t, of(`{"id":"gone","name":"canary","type":"decision"}`)), "nor is one that can't be looked up let through")
}

// The search tool leaves out the passage of an asset whose description says that it is confidential. Over the API the assistant gets it, so what it read counts as sensitive.
func TestADocumentOfWhatIsDescribedAsConfidentialIsSensitive(t *testing.T) {
	const secret, open, gone = "mrn://asset/issue/github/7", "mrn://asset/issue/github/8", "mrn://asset/issue/github/9"
	catalogue := shelf{secret: {MRN: secret, Name: "Issue 7", Description: "Confidential, not to be shared."}, open: {MRN: open, Name: "Issue 8", Description: "Open to all"}}
	s := &Service{}
	s.SetCatalog(catalogue)
	for mrn, want := range map[string]sensitivity.Class{secret: sensitivity.Sensitive, open: sensitivity.Clean, gone: sensitivity.NewClassifier(catalogue).Classify(t.Context(), sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{gone}}).Class} {
		from := s.apiOrigin(t.Context(), nil, &Operation{Path: "/api/v1/search"}, "/api/v1/search?q=loyalty", &apiResult{Status: 200, Body: []byte(`{"results":[{"name":"Issue","metadata":{"mrn":"` + mrn + `"},"matched_passage":{"text":"canary"}}]}`)})
		assert.Equal(t, want, sensitivity.NewClassifier(catalogue).Classify(t.Context(), from).Class, mrn)
	}
}

func TestATitleAModelMayNotHaveIsLeftOutOfItsRecapOnly(t *testing.T) {
	waiting := recap{text: "- Post canary", from: untracedOrigin, plain: "- " + unnamed}
	turn := modelconn.Turn{Text: []modelconn.Piece{{Text: "still waits: ", From: byMarmot}, {Text: waiting.text, From: waiting.from}, {Text: "and now?", From: byPerson}}}
	got, ok := lighter(t.Context(), turn, []recap{{}, waiting}, false)
	require.True(t, ok)
	assert.NotContains(t, joined(got.Text), "canary")
	assert.Contains(t, joined(got.Text), "and now?")
	assert.Contains(t, joined(turn.Text), "canary", "the turn itself is not changed")

	_, ok = lighter(t.Context(), got, []recap{waiting}, false)
	assert.False(t, ok, "it helps once")
	_, ok = lighter(t.Context(), modelconn.Turn{Text: []modelconn.Piece{{Text: "canary"}}}, []recap{waiting}, false)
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

func TestWhatAModelCanDoWithoutIsLeftOutOfAResult(t *testing.T) {
	turn := modelconn.Turn{Results: []modelconn.Result{
		toolResult(llm.ToolCall{ID: "1"}, "", ownWords("orders, owned by Ann (user, ann@example.com)"), false, withAddresses(t.Context(), ofCatalog, "ann@example.com")),
		toolResult(llm.ToolCall{ID: "2"}, "", ownWords("Error: Query failed: canary"), true, leavable(unplanned)),
		toolResult(llm.ToolCall{ID: "3"}, "", ownWords("kept"), false, ofCatalog),
	}}
	// The label is read back from a stored result too
	for i, h := range heldFrom(turn.Results) {
		raw, err := json.Marshal(h)
		require.NoError(t, err)
		var back held
		require.NoError(t, json.Unmarshal(raw, &back))
		turn.Results[i] = back.result()
	}
	got, ok := lighter(t.Context(), turn, nil, false)
	require.True(t, ok)
	assert.Equal(t, "orders, owned by Ann (user, (email address left out))", got.Results[0].Content)
	assert.NotContains(t, got.Results[1].Content, "canary")
	assert.True(t, got.Results[1].IsError)
	assert.Equal(t, turn.Results[2], got.Results[2])
	for _, r := range got.Results {
		assert.Equal(t, sensitivity.Clean, classOf(t, r.From))
	}
	_, ok = lighter(t.Context(), got, nil, false)
	assert.False(t, ok, "it helps once")
	_, ok = lighter(t.Context(), modelconn.Turn{Results: []modelconn.Result{{ToolResult: llm.ToolResult{Content: "canary"}}}}, nil, false)
	assert.False(t, ok, "what cannot be traced is not made lighter")
}

func TestAnAddressIsLeftOutOfNothingThatIsSensitiveForMore(t *testing.T) {
	entry := sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://decision/marmot/a"}}
	bad := derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people"})
	for _, o := range []sensitivity.Origin{untracedOrigin, bad, derived(sensitivity.Held{Class: sensitivity.UntracedText}), {Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/a"}}, together(t.Context(), entry, untracedOrigin)} {
		got := withAddresses(t.Context(), o, "ann@example.com")
		assert.False(t, canLeave(got), "%+v", o)
		assert.NotEqual(t, sensitivity.Clean, classOf(t, got))
	}

	// What a conversation holds for an address may hold more, so nothing made from it can be made lighter
	assert.False(t, canLeave(derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: leavable(hasAddress).From.Why})))

	// An entry is judged as itself once the address is out
	text, from, ok := without("by ann@example.com", withAddresses(t.Context(), entry, "ann@example.com"))
	require.True(t, ok)
	assert.Equal(t, "by (email address left out)", text)
	assert.Equal(t, entry, from)
}

func TestWhatIsAnAddress(t *testing.T) {
	for _, s := range []string{"ann@example.com", "anné@example.com", "ann@bücher.example", "ann@mail", `"ann smith"@example.com`, `{"by":"ann+x@example.com"}`, "- Ann (@ann@example.com, member)",
		"mrn://asset/table/postgresql/ann@example.com", "mrn://asset/table/postgresql@prod/ann@example.com", "|mrn://asset/table/postgresql@prod/orders|ann@example.com|", "https://ann@example.com/x", "https://example.com/?user=ann%40example.com", "https://example.com/?user=ann%2540example.com", "https://example.com/?user=anné%40example.com", "/discover/table/ann%40example.com@prod/orders", "(kind: asset), id table/postgresql@prod/ann@example.com", "(kind: asset), id ann@example.com"} {
		assert.True(t, hasAddresses(s), s)
		assert.False(t, hasAddresses(addresses(s, func() {})), s)
		assert.NotContains(t, addresses(s, func() {}), "ann")
	}
	for _, s := range []string{"mrn://asset/postgresql/orders@prod/public", "mrn://asset/table/postgresql@prod/orders", "mrn://asset/table/postgresql@eu.prod/orders", "url: https://marmot.example/discover/Table/PostgreSQL@prod/orders", "/discover/table/postgresql%40prod/orders", "(kind: asset), id table/postgresql@eu.prod/orders", "(kind: asset), id Materialized View/SQL Server@prod/orders, titled \"orders\"", "Ann (@ann)", "at 5 @ noon", ""} {
		assert.False(t, hasAddresses(s), s)
		assert.Equal(t, s, addresses(s, func() {}))
	}
}

// What a source holds of an asset is judged by the marks on the asset, also when somebody marks it after it was read.
func TestTheTextOfASourceIsJudgedByItsAsset(t *testing.T) {
	const issue = "mrn://asset/issue/github/7"
	s := &Service{}
	card := func(meta map[string]string) sensitivity.Origin {
		return s.catalogOrigin(t.Context(), "fetch", "# Issue 7", map[string]any{"items": []map[string]any{{"id": issue, "kind": "asset", "text": "# Issue 7", "metadata": meta}}}, false)
	}
	marked, open := sensitivity.NewClassifier(shelf{issue: {MRN: issue, Name: "Issue 7", Tags: []string{"pii"}}}), sensitivity.NewClassifier(shelf{issue: {MRN: issue, Name: "Issue 7"}})
	assert.Equal(t, sensitivity.Sensitive, marked.Classify(t.Context(), card(map[string]string{"text_from": "GitHub"})).Class)
	assert.Equal(t, sensitivity.Clean, open.Classify(t.Context(), card(map[string]string{"text_from": "GitHub"})).Class)
	assert.Equal(t, sensitivity.Clean, marked.Classify(t.Context(), card(nil)).Class, "a card without it, as before")
}
