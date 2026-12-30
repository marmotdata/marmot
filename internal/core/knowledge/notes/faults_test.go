package notes_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/team"
)

// What the caller can put right is said to them, and not answered as a fault of Marmot's.
func TestCreateSaysWhatTheCallerCanPutRight(t *testing.T) {
	var long strings.Builder
	for i := 0; long.Len() < 1<<20; i++ {
		fmt.Fprintf(&long, "word%d ", i)
	}
	for name, change := range map[string]func(*notes.CreateInput){
		"an owner who is not there":   func(in *notes.CreateInput) { in.Owners = &[]notes.Owner{{Type: "user", ID: uuid.NewString()}} },
		"a null character in a field": func(in *notes.CreateInput) { in.Fields = map[string]any{"deciders": []any{"a\x00b"}} },
		"a null character in a rule": func(in *notes.CreateInput) {
			in.Rules = []knowledge.RuleInput{{SelectorType: "tag", SelectorValue: "a\x00b"}}
		},
		"a null character in a link":    func(in *notes.CreateInput) { in.Links = []knowledge.LinkInput{{TargetID: "a\x00b"}} },
		"a text too long to be indexed": func(in *notes.CreateInput) { in.Content = long.String() },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			in := decision()
			change(&in)
			_, err := w.notes.Create(t.Context(), w.alice, in)
			assert.Equal(t, "0 0 0 0 0", w.left())
			assert.ErrorIs(t, err, knowledge.ErrInvalid)
		})
	}
}

// unread saves an entry and then cannot read it back, as when the connection goes in between.
type unread struct{ knowledge.Service }

func (u unread) Save(ctx context.Context, id string, in knowledge.SaveInput, by string) (*knowledge.Entry, error) {
	if _, err := u.Service.Save(ctx, id, in, by); err != nil {
		return nil, err
	}
	return nil, errors.New("reading the entry back failed")
}

// An entry that was saved but not read back stands whole, and so does its taking the place of another.
func TestCreateKeepsAnEntryThatWasSavedButNotReadBack(t *testing.T) {
	w := newWorld(t)
	accepted := func(title string) notes.CreateInput {
		return notes.CreateInput{Kind: "decision", Title: title, Content: "x", Status: "accepted", Fields: map[string]any{"decided_at": "2026-01-01"}}
	}
	old, err := w.notes.Create(t.Context(), w.alice, accepted("Old"))
	require.NoError(t, err)
	in := accepted("New")
	in.Supersedes = &old.AssetID
	broken := notes.New(asset.NewService(asset.NewPostgresRepository(w.db, quiet{})), unread{w.entries}, docs.NewService(docs.NewPostgresRepository(w.db)), team.NewService(team.NewPostgresRepository(w.db)))
	made, err := broken.Create(t.Context(), w.alice, in)
	require.NoError(t, err)
	assert.Equal(t, "accepted", made.Status)
	assert.Equal(t, "2 2 0 2 2", w.left(), "both entries are whole")
	assert.Equal(t, "accepted superseded", w.text(`SELECT string_agg(k.status, ' ' ORDER BY a.name) FROM knowledge_entries k JOIN assets a ON a.id = k.asset_id`))
}
