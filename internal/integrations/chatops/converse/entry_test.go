package converse

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	knowledgeapi "github.com/marmotdata/marmot/internal/api/v1/knowledge"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	knowledgenotes "github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/pkg/config"
)

type quiet struct{ metrics.Recorder }

func (quiet) RecordDBQuery(context.Context, string, time.Duration, bool) {}

// savesEntries has the world make knowledge entries as the server does.
func (w *world) savesEntries() {
	common.SetChatWrites([]common.Route{{Method: http.MethodPost, Path: "/api/v1/knowledge/entries"}})
	entries := knowledge.NewService(knowledge.NewPostgresRepository(w.db))
	made := knowledgenotes.New(asset.NewService(asset.NewPostgresRepository(w.db, quiet{})), entries, docs.NewService(docs.NewPostgresRepository(w.db)), team.NewService(team.NewPostgresRepository(w.db)))
	for _, r := range knowledgeapi.NewHandler(entries, made, w.users, w.api.auth, &config.Config{}).Routes() {
		f := r.Handler
		for i := len(r.Middleware) - 1; i >= 0; i-- {
			f = r.Middleware[i](f)
		}
		w.mux.HandleFunc(r.Method+" "+r.Path, f)
	}
}

func entry(content string) *llm.Reply {
	in, _ := json.Marshal(map[string]any{"operation": "postKnowledgeEntry", "body": map[string]any{"kind": "decision", "title": "Read refunds from refunds_v2", "content": content}})
	return &llm.Reply{Calls: []llm.ToolCall{{ID: "c1", Name: "call_api", Input: in}}, Stop: llm.StopToolUse}
}

const entriesMade = `SELECT concat_ws(' ', (SELECT COUNT(*) FROM assets), (SELECT COUNT(*) FROM knowledge_entries), (SELECT COUNT(*) FROM doc_pages))`

// What a thread decided becomes a draft entry once the person who asked approves it in a direct message, in the words they were shown.
func TestFromAThreadToAKnowledgeEntry(t *testing.T) {
	const decided = "Refunds are read from `refunds_v2`.\n\nSam and Bob decided it."
	w := newWorld(t, entry(decided), says("I wrote it down."))
	w.savesEntries()
	w.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, w.people["alice"].ID)
	k := inThread(t, w, "sam: Which table has refunds?", "bob: refunds_v2 from now on")
	k.tag("alice", "write down what we decided here")

	inChannel, alone := k.change("C1"), k.change("DALICE")
	assert.NotContains(t, inChannel.buttons, "Approve")
	for _, words := range []string{"Add the decision Read refunds from refunds_v2", "Proposed, not in force yet", "Sam and Bob decided it."} {
		assert.Contains(t, alone.text, words)
	}
	for _, raw := range []string{"/api/v1", "content", "{"} {
		assert.NotContains(t, alone.text, raw)
	}
	require.Contains(t, alone.buttons, "Approve")
	assert.Equal(t, "0 0 0", w.text(entriesMade))

	assert.Equal(t, notYours, k.press("bob", alone.buttons["Approve"], alone))
	assert.Equal(t, "0 0 0", w.text(entriesMade))
	assert.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
	assert.Equal(t, "1 1 1", w.text(entriesMade))
	assert.Equal(t, decided, w.text(`SELECT content FROM doc_pages`))
	assert.Equal(t, "proposed", w.text(`SELECT status FROM knowledge_entries`))
	assert.Equal(t, w.people["alice"].ID, w.text(`SELECT user_id::text FROM asset_owners`))
	assert.Contains(t, k.change("DALICE").text, "Added the decision")
}

func TestALongEntryIsApprovedInMarmot(t *testing.T) {
	w := newWorld(t, entry(strings.Repeat("Sam and Bob decided it. ", 1000)))
	w.savesEntries()
	w.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, w.people["alice"].ID)
	k := inThread(t, w, "bob: refunds_v2 from now on")
	k.tag("alice", "write down what we decided here")
	alone := k.change("DALICE")
	assert.Contains(t, alone.text, "too long to show here in full")
	assert.Contains(t, alone.text, "…", "what is left out is seen to be")
	assert.NotContains(t, alone.buttons, "Approve")
	assert.Equal(t, "0 0 0", w.text(entriesMade))
}

// Approving is not a way round what the person may do.
func TestSomeoneWhoMayNotWriteMakesNoEntry(t *testing.T) {
	w := newWorld(t, entry("Sam decided it."), says("You may not."))
	w.savesEntries()
	k := inThread(t, w, "bob: refunds_v2 from now on")
	k.tag("bob", "write down what we decided here")
	if on := k.change("DBOB"); on.buttons["Approve"] != "" {
		k.press("bob", on.buttons["Approve"], on)
	}
	assert.Equal(t, "0 0 0", w.text(entriesMade))
}
