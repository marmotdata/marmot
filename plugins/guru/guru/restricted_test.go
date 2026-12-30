package guru

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Card c3 is the only card of the home folder and c1 sits in two folders. Folder f3 holds nothing else.
func TestOnlyCardsForTheWholeCollectionAreKept(t *testing.T) {
	for name, status := range map[string]any{"private": "PRIVATE", "not sent": nil, "not known here": "GROUP"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			for _, id := range []string{c1, c5} {
				f.cards[id]["shareStatus"] = status
			}
			f.cards[c2]["shareStatus"] = "PUBLIC"
			r, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"collections": []any{col1}}))
			require.NoError(t, err)

			kept, named := []string{}, []string{}
			for _, a := range r.Assets {
				switch {
				case a.Type != cardType:
				case a.AttachOnly:
					assert.Nil(t, a.Name)
					named = append(named, *a.MRN)
				default:
					kept = append(kept, *a.MRN)
				}
			}
			at := "mrn://asset/card/guru/"
			assert.ElementsMatch(t, []string{at + c2, at + c3}, kept)
			assert.Equal(t, []string{at + c1, at + c5}, named, "a folder is sent empty, so Marmot is told which cards went")
			raw, err := json.Marshal(r)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "Restore a database")
			assert.NotContains(t, string(raw), "Checklist")
			for _, e := range r.Lineage {
				assert.NotContains(t, []string{at + c1, at + c5}, e.Target)
			}
		})
	}
}
