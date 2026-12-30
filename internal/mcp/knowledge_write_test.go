package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/pkg/config"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubKnowledge struct{}

func (stubKnowledge) Get(context.Context, string) (*knowledge.Entry, error) { return nil, nil }
func (stubKnowledge) List(context.Context, knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	return nil, 0, nil
}
func (stubKnowledge) About(context.Context, string, knowledge.AboutFilter) (*knowledge.AboutPage, error) {
	return &knowledge.AboutPage{}, nil
}

func (stubKnowledge) Held(context.Context, []string) (map[string]string, error) { return nil, nil }

type stubDocs struct{}

func (stubDocs) GetPageTree(context.Context, docs.EntityType, string) (*docs.PageTree, error) {
	return &docs.PageTree{}, nil
}

type stubNotes struct {
	err  error
	made *notes.CreateInput
}

func (s stubNotes) Create(_ context.Context, _ auth.Principal, in notes.CreateInput) (*knowledge.Entry, error) {
	if s.made != nil {
		*s.made = in
	}
	return &knowledge.Entry{AssetID: "e1"}, s.err
}

func toolNames(t *testing.T, s *Server, p auth.Principal) []string {
	t.Helper()
	names, _ := listTools(t, s, p)
	return names
}

func listTools(t *testing.T, s *Server, p auth.Principal) ([]string, string) {
	t.Helper()
	server := s.CreateMCPServer(context.Background(), p, "")
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil)
	ct, st := mcpsdk.NewInMemoryTransports()
	_, err := server.Connect(context.Background(), st, nil)
	require.NoError(t, err)
	session, err := client.Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	defer session.Close()
	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names, session.InitializeResult().Instructions
}

func TestCreateKnowledgeOnlyOfferedToWriters(t *testing.T) {
	s := NewServer(nil, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, stubKnowledge{}, stubDocs{}).WithNotes(stubNotes{})

	writer := stubPrincipal{permissions: map[string]bool{"assets:manage": true}}
	names, instructions := listTools(t, s, writer)
	assert.Contains(t, names, "create_knowledge")
	assert.Contains(t, names, "search_knowledge")
	assert.Contains(t, instructions, "create_knowledge only after the user says yes")

	reader := stubPrincipal{permissions: map[string]bool{"assets:view": true}}
	names, instructions = listTools(t, s, reader)
	assert.NotContains(t, names, "create_knowledge")
	assert.Contains(t, names, "read_knowledge")
	assert.NotContains(t, instructions, "create_knowledge", "read-only callers must not be told they can save")
}

func TestCreateKnowledgeRefusesReadOnlyCallerAtCallTime(t *testing.T) {
	tc := &ToolContext{principal: stubPrincipal{permissions: map[string]bool{"assets:view": true}}, knowledgeService: stubKnowledge{}, docsService: stubDocs{}, notes: stubNotes{}}
	res, _, err := tc.createKnowledge(context.Background(), nil, CreateKnowledgeInput{Kind: "runbook", Title: "x", Summary: "x", Writeup: "x"})
	require.NoError(t, err)
	assert.True(t, res.IsError)
}

func TestPreviewIDBindsContentCallerAndTime(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	alice := &ToolContext{principal: stubPrincipal{}, previewKey: key}
	args := CreateKnowledgeInput{Kind: "runbook", Title: "Restart Flux", Summary: "Make Flux apply a push now.", Writeup: "1. Run make flux-reconcile."}

	id := alice.previewID(args, time.Now().Add(previewTTL))
	assert.True(t, alice.validPreview(args, id), "the preview's own arguments are approved")

	withID := args
	withID.PreviewID = id
	assert.True(t, alice.validPreview(withID, id), "sending the preview_id back doesn't change what was approved")

	changed := args
	changed.Writeup = "1. Run make flux-reconcile.\n2. Also delete the namespace."
	assert.False(t, alice.validPreview(changed, id), "content changed after the preview needs a new preview")

	expired := alice.previewID(args, time.Now().Add(-time.Minute))
	assert.False(t, alice.validPreview(args, expired), "an expired preview is refused")

	otherKey := &ToolContext{principal: stubPrincipal{}, previewKey: []byte("another key, as after a restart.")}
	assert.False(t, otherKey.validPreview(args, id), "a preview from before a restart is refused")

	assert.False(t, alice.validPreview(args, "garbage"))
}

func TestFindSecret(t *testing.T) {
	secrets := map[string]string{
		"aws":        "export AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE",
		"github":     "token ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"marmot":     "X-API-Key: mrmt_u_i_xABmjqX-QIJcyZDyAAmvpiDpkSIXX",
		"private":    "-----BEGIN OPENSSH PRIVATE KEY-----",
		"connection": "postgres://marmot:s3cretpass@db.internal:5432/marmot",
	}
	for name, text := range secrets {
		assert.NotEmpty(t, findSecret(text), name)
	}

	clean := []string{
		"Read the password from the secret manager.",
		`printf %s "$VALUE" | gcloud secrets versions add <secret> --data-file=-`,
		"postgres://marmot:${PG_PASSWORD}@db.internal:5432/marmot",
		"password: <database-password>",
		"password: varchar(255), hashed with bcrypt",
		fieldsText(map[string]any{"address": "postgres://marmot:<password>@db.internal/marmot"}),
		"Set api_key to ${MARMOT_API_KEY}.",
		"kubectl -n monitoring logs deploy/alloy",
	}
	for _, text := range clean {
		assert.Empty(t, findSecret(text), text)
	}
}

func TestSimilarTitles(t *testing.T) {
	assert.True(t, similarTitles("WAL archive stuck", "Postgres WAL archive stuck"))
	assert.True(t, similarTitles("Force Flux to reconcile", "Make Flux reconcile now"))
	assert.False(t, similarTitles("Test entry please ignore", "WAL archive stuck"))
	assert.False(t, similarTitles("Update Logto's emails and sign-in page", "Test entry please ignore"))
}

// A create refused by the limit is not a passing failure, so the agent gets the limit's message and is told not to retry.
func TestSaveKnowledgeOverTheLimitSaysNotToRetry(t *testing.T) {
	tc := &ToolContext{principal: stubPrincipal{}, notes: stubNotes{err: &limits.ErrLimitExceeded{Resource: limits.ResourceAssets, Current: 20, Limit: 20}}}
	res, _, err := tc.saveKnowledge(context.Background(), CreateKnowledgeInput{Kind: "runbook", Title: "Restart the loader", Summary: "x", Writeup: "x"}, knowledgePlan{})
	require.NoError(t, err)
	text := res.Content[0].(*mcpsdk.TextContent).Text
	assert.True(t, res.IsError)
	assert.Contains(t, text, "You have reached the limit of 20 assets for this Marmot instance.")
	assert.NotContains(t, text, "Retry the same call")
	assert.Contains(t, text, "do not retry")
	assert.Contains(t, text, "limit_exceeded", "the code matches the REST answer")
}

// What is saved is what the preview showed, as a draft linked to what it applies to.
func TestSaveKnowledgeSavesWhatThePreviewShowed(t *testing.T) {
	var made notes.CreateInput
	kind, _ := knowledge.KindByID("runbook")
	tc := &ToolContext{principal: stubPrincipal{}, notes: stubNotes{made: &made}}
	res, _, err := tc.saveKnowledge(context.Background(), CreateKnowledgeInput{Kind: "runbook", Title: " Restart the loader ", Summary: "Get it going.", Writeup: "\n1. Restart it.\n"},
		knowledgePlan{kind: kind, status: "draft", fields: map[string]any{"escalation_contact": "#data"}, targets: []*asset.Asset{{ID: "a1"}}})
	require.NoError(t, err)
	assert.Contains(t, res.Content[0].(*mcpsdk.TextContent).Text, `Saved "Restart the loader" as a draft runbook (id e1)`)
	assert.Equal(t, notes.CreateInput{
		Kind: "runbook", Title: "Restart the loader", Summary: "Get it going.", Content: "1. Restart it.\n", Status: "draft", Via: "mcp",
		Fields: map[string]any{"escalation_contact": "#data"}, Links: []knowledge.LinkInput{{Relation: "applies_to", TargetID: "a1"}},
	}, made)
}
