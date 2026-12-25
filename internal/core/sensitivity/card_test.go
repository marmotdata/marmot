package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestACardIsJudgedByWhatMarmotTellsByNow(t *testing.T) {
	const at = "mrn://asset/table/postgresql/shop.public.crates"
	crates := Asset{MRN: at, Name: "crates", Columns: []Column{{Name: "status"}, {Name: "email"}}}
	was := Card(t.Context(), fakeCatalog{assets: map[string]Asset{at: crates}}, at)
	require.Len(t, was, 1)
	assert.Equal(t, []string{"email"}, was[0].Columns)

	now := func(c fakeCatalog, o Origin) Class {
		return NewClassifier(c).Classify(t.Context(), Origin{Kind: Catalog, Beside: []Origin{o}}).Class
	}
	assert.Equal(t, Clean, now(fakeCatalog{assets: map[string]Asset{at: crates}}, was[0]))
	tagged := crates
	tagged.Tags = []string{"pii"}
	assert.Equal(t, Sensitive, now(fakeCatalog{assets: map[string]Asset{at: tagged}}, was[0]))
	assert.Equal(t, UntracedText, now(fakeCatalog{}, was[0]), "a table that is gone")
	assert.Empty(t, Card(t.Context(), fakeCatalog{assets: map[string]Asset{at: tagged}}, at), "it has no more to leave out")

	// Where it can't be read at first, the card is taken to have told everything
	unread := Card(t.Context(), fakeCatalog{unreadable: map[string]bool{at: true}}, at)
	require.Len(t, unread, 1)
	assert.Equal(t, Sensitive, now(fakeCatalog{assets: map[string]Asset{at: crates}}, unread[0]))
	assert.Equal(t, Clean, NewClassifier(nil).Classify(t.Context(), was[0]).Class, "what is asked without a catalogue is what a fresh card is")
}
