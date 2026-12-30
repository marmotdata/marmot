package v1

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

const (
	invoicesID  = "0b8f6f0e-3f0b-4c55-9f0e-1f6f3a0f7c11"
	invoicesMRN = "mrn://asset/table/postgres/invoices"
)

// notes has ada ask for a page on the invoices table, which the model addresses by entity.
func askedNote(t *testing.T, entity string) (*slackServer, slackMessage) {
	t.Helper()
	s := newSlackServer(t, withSlackBot)
	s.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'invoices', $2, 'Table', '{postgres}', 'ada')`, invoicesID, invoicesMRN)
	in, err := json.Marshal(map[string]any{
		"operation": "postDocsEntityPages", "path_params": map[string]string{"entityType": "asset", "entityId": entity}, "body": map[string]string{"title": "Retention", "content": "We keep them for seven years."},
	})
	require.NoError(t, err)
	require.NoError(t, s.server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "notes", Name: "Notes", Model: "notes", ContextTokens: 200_000, ReadOnly: true},
		Build: func(modelconn.Purpose) (llm.ChatModel, error) {
			return &llmtest.Recorder{Answer: func(r llmtest.Request) (*llm.Reply, error) {
				if len(r.Turn.Results) > 0 {
					return &llm.Reply{Text: "I have asked for it.", Stop: llm.StopEnd}, nil
				}
				return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "call_api", Input: in}}}, nil
			}}, nil
		},
	}))
	_, err = s.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: "notes", TasksModelID: "notes"}, "")
	require.NoError(t, err)
	s.opened()
	s.link("ada")
	s.says("ada", "", "write down on the invoices table that we keep them for seven years")
	return s, s.sees("DADA", "Approve")
}

// The console keeps an asset's pages by its MRN, so that is how a page is asked for.
func TestTheCardOfAPageSaysWhichTableItIsFor(t *testing.T) {
	_, card := askedNote(t, invoicesMRN)
	require.Contains(t, card.text, "Add the page Retention to invoices")
}

// A page that says it was added has to be where the table's own page looks for it.
func TestAPageAddedByAnAssetsIDIsOnTheAsset(t *testing.T) {
	s, card := askedNote(t, invoicesID)
	s.presses("ada", card, "Approve")
	s.sees("DADA", "Added the page Retention to invoices")
	require.Equal(t, 1, s.count(`SELECT COUNT(*) FROM doc_pages WHERE entity_id = (SELECT mrn FROM assets WHERE id = '`+invoicesID+`')`), "the page is kept where the table's page does not show it")
}

// A model or a client can name a parent that is no id at all, which is their mistake and not the server's.
func TestAPageUnderAParentThatIsNoIDIsRefused(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'invoices', $2, 'Table', '{postgres}', 'ada')`, invoicesID, invoicesMRN)
	for _, parent := range []string{"the runbook", "urn:uuid:" + invoicesID} {
		w := s.as["ada"](http.MethodPost, "/api/v1/docs/entity/asset/pages?entity_id="+invoicesID, `{"title":"Retention","parent_id":"`+parent+`"}`)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", parent, w.Body)
	}
}
