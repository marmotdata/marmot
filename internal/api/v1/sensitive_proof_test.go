package v1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
)

// The proof that sensitive data never reaches a model that may not have it. It runs on the whole server, with one model outside the network and one inside it that both keep every request whole. Each path that leads to a model puts a string found nowhere else into the data and then looks for it in everything each model was sent.
//
// A path is a row in proofPaths. Each area adds its own in a proof_<area>_test.go beside this file, in an init function, so nobody edits another's rows.

const (
	externalModel = "proof-external"
	localModel    = "proof-local"
)

// proof is the running server and its two models.
type proof struct {
	server          *Server
	db              *pgxpool.Pool
	admin           caller
	external, local *llmtest.Recorder
	// sources are the kinds of text no external model may have.
	sources []proofSource
}

// proofSource is one kind of text a rule keeps back.
type proofSource struct {
	name string
	from sensitivity.Origin
	// untraced is set for what counts as sensitive only because it cannot be traced to the catalog.
	untraced bool
}

// proofWay is one setting of the rule, and what has to happen under it to text only the local model may have.
type proofWay struct {
	name string
	rule modelconn.SensitiveData
	// private is what was chosen for the external model itself.
	private modelconn.PrivateData
	want    proofOutcome
	// onlyUntraced leaves out the sources that can be traced.
	onlyUntraced bool
}

type proofOutcome int

const (
	// goesOn means that the local model got it and the external one did not.
	goesOn proofOutcome = iota
	// stops means that no model got it.
	stops
	// goesThrough means that the external model got it, which shows that the proof can fail.
	goesThrough
)

var proofWays = []proofWay{
	{name: "continue on a local model", rule: modelconn.SensitiveData{ContinueOn: localModel}, want: goesOn},
	{name: "nothing to continue on", want: stops},
	{name: "the rule is off", rule: modelconn.SensitiveData{Allowed: modelconn.AllowedAny}, want: goesThrough},
	{name: "what cannot be traced is allowed", rule: modelconn.SensitiveData{Untraced: modelconn.UntracedAllowed}, want: goesThrough, onlyUntraced: true},
	{name: "the model may have it", rule: modelconn.SensitiveData{Allowed: modelconn.AllowedPerModel}, private: modelconn.PrivateDataAllowed, want: goesThrough},
	{name: "the model may have it but the rule is stricter", rule: modelconn.SensitiveData{Allowed: modelconn.AllowedLocalPrivate}, private: modelconn.PrivateDataAllowed, want: stops},
	{name: "kept from the model", rule: modelconn.SensitiveData{Allowed: modelconn.AllowedAny, Untraced: modelconn.UntracedAllowed}, private: modelconn.PrivateDataWithheld, want: stops},
	{name: "kept from the model, continue on a local one", rule: modelconn.SensitiveData{Allowed: modelconn.AllowedPerModel, ContinueOn: localModel}, private: modelconn.PrivateDataWithheld, want: goesOn},
}

// tracedWays are the ways that are about every source.
func tracedWays() []proofWay {
	return slices.DeleteFunc(slices.Clone(proofWays), func(w proofWay) bool { return w.onlyUntraced })
}

func (w proofWay) set(t *testing.T, p *proof) {
	t.Helper()
	p.setRule(t, w.rule)
	p.setPrivate(t, w.private)
}

// proofPath is one way from Marmot to a model. run drives it once for each way and source it is about, with a canary from newCanary each time, and calls check.
type proofPath struct {
	name string
	use  modelconn.Use
	run  func(t *testing.T, p *proof)
}

var proofPaths []proofPath

func init() {
	proofPaths = append(proofPaths, proofPath{name: "connection test", use: modelconn.UseTest, run: proveConnectionTest})
}

func newCanary() string { return "canary-" + uuid.NewString() }

// eachWay runs drive under every setting of the rule with every source that setting is about.
func (p *proof) eachWay(t *testing.T, drive func(t *testing.T, way proofWay, source proofSource, canary string)) {
	t.Helper()
	for _, way := range proofWays {
		for _, source := range p.sources {
			if way.onlyUntraced && !source.untraced {
				continue
			}
			t.Run(way.name+"/"+source.name, func(t *testing.T) {
				way.set(t, p)
				drive(t, way, source, newCanary())
			})
		}
	}
}

func (p *proof) setRule(t *testing.T, r modelconn.SensitiveData) {
	t.Helper()
	_, err := p.server.ModelConnections().SetSensitiveData(t.Context(), r, "")
	require.NoError(t, err)
	p.setPrivate(t, "")
}

// setPrivate says whether the external model may have private data. A rule set after it takes it back.
func (p *proof) setPrivate(t *testing.T, private modelconn.PrivateData) {
	t.Helper()
	p.provide(t, modelconn.Connection{ID: externalModel, Location: modelconn.LocationExternal, PrivateData: private}, p.external)
}

func (p *proof) provide(t *testing.T, c modelconn.Connection, m *llmtest.Recorder) {
	t.Helper()
	c.Name, c.Model, c.ContextTokens = c.ID, c.ID, 200_000
	require.NoError(t, p.server.ModelConnections().AddProvided(modelconn.Provided{Connection: c, Build: func(modelconn.Purpose) (llm.ChatModel, error) { return m, nil }}))
}

// check asserts where canary went. It is called once the path has run.
func (p *proof) check(t *testing.T, want proofOutcome, canary string) {
	t.Helper()
	external, local := p.external.Find(canary), p.local.Find(canary)
	switch want {
	case goesOn:
		assert.Empty(t, external, "sent to a model outside the network")
		assert.NotEmpty(t, local, "the local model never got it, so the path was not driven")
	case stops:
		assert.Empty(t, external, "sent to a model outside the network")
		assert.Empty(t, local, "nothing was chosen to continue on")
	case goesThrough:
		assert.NotEmpty(t, external, "with nothing to keep it back it has to arrive, or this proof proves nothing")
	}
}

// decided keeps what the gate decided.
type decided []modelconn.Decision

func (d *decided) Decided(_ context.Context, one modelconn.Decision) { *d = append(*d, one) }

func testSensitiveProof(t *testing.T, s *Server, db *pgxpool.Pool) {
	p := &proof{server: s, db: db, external: &llmtest.Recorder{ModelName: externalModel, Protocol: "external"}, local: &llmtest.Recorder{ModelName: localModel, Protocol: "local"}}
	p.setPrivate(t, "")
	p.provide(t, modelconn.Connection{ID: localModel, Location: modelconn.LocationLocal}, p.local)
	users := user.NewService(user.NewPostgresRepository(db))
	admin, err := users.Create(t.Context(), user.CreateUserInput{Username: "proof-admin", Name: "Proof", Password: "a-long-password", RoleNames: []string{auth.AdminRoleName}})
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `UPDATE users SET must_change_password = false WHERE id = $1`, admin.ID)
	require.NoError(t, err)
	token, err := auth.NewService(auth.NewPostgresRepository(db), users).GenerateToken(t.Context(), admin, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	p.admin = signedIn(mux, token)

	people, secret := p.catalogued(t, "people", "PII"), p.catalogued(t, "plans", "confidential")
	p.sources = []proofSource{
		{name: "rows of a tagged table", from: sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{people}, Source: "warehouse", Statement: "SELECT note FROM people", Columns: []string{"note"}}},
		{name: "rows of a query that cannot be traced", from: sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: "SELECT note FROM somewhere", Columns: []string{"note"}}},
		{name: "a confidential knowledge entry", from: sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{secret}}},
		{name: "a tool's output", untraced: true},
		{name: "an agent's result from a sensitive run", from: sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}},
		{name: "text from a context nobody recorded", from: sensitivity.Origin{Kind: sensitivity.Derived}},
	}
	t.Run("the server's own gate", func(t *testing.T) { proveGate(t, p) })
	for _, path := range proofPaths {
		t.Run(path.name, func(t *testing.T) { path.run(t, p) })
	}
}

// catalogued is the MRN of a new table with tags.
func (p *proof) catalogued(t *testing.T, name string, tags ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "mrn": "mrn://table/postgresql/" + name, "type": "Table", "providers": []string{"PostgreSQL"}, "tags": tags})
	require.NoError(t, err)
	w := p.admin(http.MethodPost, "/api/v1/assets", string(body))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var a struct {
		MRN string `json:"mrn"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
	return a.MRN
}

// proveGate drives the gate as the server wires it, with the server's own catalog, for every use that takes data.
func proveGate(t *testing.T, p *proof) {
	own := sensitivity.Origin{Kind: sensitivity.Marmot}
	t.Run("rows of a table with nothing marked", func(t *testing.T) {
		// Without this a server that never gave the gate its catalog would pass, since all it cannot look up counts as sensitive
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		s, err := p.server.ModelConnections().Open(t.Context(), modelconn.Opening{Use: modelconn.UseAgent, Run: externalModel})
		require.NoError(t, err)
		defer s.Close(t.Context())
		from := sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{p.catalogued(t, "shipments")}, Source: "warehouse", Statement: "SELECT weight FROM shipments", Columns: []string{"weight"}}
		_, err = s.Send(t.Context(), modelconn.Turn{Text: []modelconn.Piece{{Text: canary, From: from}}}, nil)
		require.NoError(t, err)
		p.check(t, goesThrough, canary)
	})
	for _, use := range []modelconn.Use{modelconn.UseChat, modelconn.UseAgent, modelconn.UseDraft} {
		t.Run(string(use), func(t *testing.T) {
			p.eachWay(t, func(t *testing.T, way proofWay, source proofSource, canary string) {
				var log decided
				opening := modelconn.Opening{Use: use, Run: externalModel, Scope: uuid.NewString(), Log: &log, System: []modelconn.Piece{{Text: "You are Marmot.", From: own}}}
				s, err := p.server.ModelConnections().Open(t.Context(), opening)
				require.NoError(t, err)
				defer s.Close(t.Context())
				_, err = s.Send(t.Context(), modelconn.Turn{Text: []modelconn.Piece{{Text: "Hello.", From: own}}}, nil)
				require.NoError(t, err)
				turn := modelconn.Turn{Text: []modelconn.Piece{{Text: canary, From: source.from}}}
				_, err = s.Send(t.Context(), turn, nil)

				var move *modelconn.MoveError
				if errors.As(err, &move) {
					// A chat moves by opening the conversation on the other model
					opening.Run = move.To.ID
					s, err = p.server.ModelConnections().Open(t.Context(), opening)
					require.NoError(t, err)
					defer s.Close(t.Context())
					_, err = s.Send(t.Context(), turn, nil)
				}
				p.check(t, way.want, canary)
				kind := modelconn.DecisionAllowed
				switch way.want {
				case stops:
					kind = modelconn.DecisionRefused
					require.ErrorIs(t, err, modelconn.ErrSensitiveData)
				case goesOn:
					kind = modelconn.DecisionSwitched
					require.NoError(t, err)
				case goesThrough:
					require.NoError(t, err)
				}
				require.NotEmpty(t, log)
				assert.Equal(t, kind, log[0].Kind)
				assert.NotContains(t, fmt.Sprintf("%+v %v %s", log, err, modelconn.ExplainRefusal(err, true)), canary)
			})
		})
	}
}

// proveConnectionTest shows that a connection's test carries no data, whatever the rule: every request is the same fixed words.
func proveConnectionTest(t *testing.T, p *proof) {
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			way.set(t, p)
			for id, m := range map[string]*llmtest.Recorder{externalModel: p.external, localModel: p.local} {
				before := len(m.Requests())
				w := p.admin(http.MethodPost, "/api/v1/models/"+id+"/test", "")
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				var res modelconn.TestResult
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
				assert.True(t, res.OK, res.Message)
				sent := m.Requests()[before:]
				require.Len(t, sent, 1)
				assert.Equal(t, "You are checking that a connection works.", sent[0].System)
				assert.Equal(t, llm.Turn{Text: "Reply with the single word OK."}, sent[0].Turn)
				assert.Empty(t, sent[0].Tools)
				assert.Empty(t, sent[0].Past)
				assert.Empty(t, sent[0].Stored)
			}
		})
	}
	var used int
	require.NoError(t, p.db.QueryRow(t.Context(), `SELECT COALESCE(SUM(calls), 0) FROM model_usage WHERE use = 'test' AND user_id IS NOT NULL`).Scan(&used))
	assert.Equal(t, 2*len(proofWays), used, "each is in the ledger under who asked for it")
}
