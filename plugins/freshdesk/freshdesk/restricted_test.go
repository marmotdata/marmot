package freshdesk

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Folder 21 holds article 31 and folder 22, which holds article 33.
func TestAFolderForOnlySomeIsLeftOutWithWhatIsInIt(t *testing.T) {
	for name, visibility := range map[string]any{"companies": 4, "bots": 5, "contact segments": 6, "company segments": 7, "not known here": 8, "not sent": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.override(get("/api/v2/solutions/categories/11/folders", []obj{{"id": 21, "name": "Accounts", "visibility": visibility, "sub_folders_count": 1}}))
			res, err := f.source().Discover(t.Context(), f.config(nil))
			require.NoError(t, err)
			assets := byMRN(res)
			assert.Contains(t, assets, mrnOf("solution-category", "11"))
			assert.Contains(t, assets, mrnOf("solution-folder", "23"))
			for _, m := range []string{mrnOf("solution-folder", "21"), mrnOf("solution-folder", "22"), mrnOf("solution-article", "31"), mrnOf("solution-article", "33")} {
				assert.NotContains(t, assets, m)
			}
			raw, err := json.Marshal(res)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "Accounts")
			assert.Empty(t, res.Documentation)
			assert.Empty(t, f.calls("GET", "/api/v2/solutions/folders/21/articles"), "its articles are not even read")
		})
	}
}
