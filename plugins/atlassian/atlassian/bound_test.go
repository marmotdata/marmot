package atlassian

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoundQuery(t *testing.T) {
	scope := `project in ("ENG")`
	for query, want := range map[string]string{
		"":                                       `project in ("ENG") ORDER BY updated DESC`,
		"ORDER BY created ASC":                   `project in ("ENG") ORDER BY created ASC`,
		`status = Done`:                          `project in ("ENG") AND (status = Done) ORDER BY updated DESC`,
		`summary ~ "order by (x" order  by rank`: `project in ("ENG") AND (summary ~ "order by (x") order  by rank`,
		`a = 1 OR b = 2`:                         `project in ("ENG") AND (a = 1 OR b = 2) ORDER BY updated DESC`,
		`summary ~ 'it\'s )' AND reorder = 1`:    `project in ("ENG") AND (summary ~ 'it\'s )' AND reorder = 1) ORDER BY updated DESC`,
	} {
		got, err := boundQuery(scope, query, "ORDER BY updated DESC")
		require.NoError(t, err, query)
		assert.Equal(t, want, got, query)
	}
	for _, query := range []string{
		`x = 1) OR (project = SEC`,
		`x = 1) OR project = SEC OR (y = 2`,
		`summary ~ "unterminated`,
		`(x = 1`,
		`x = 1 ORDER BY a ORDER BY b`,
		`summary ~ "a\"`,
		`summary ~ a\" ) OR (key = SEC-1 AND summary ~ "x\"y"`,
		`summary ~ a\ b`,
	} {
		_, err := boundQuery(scope, query, "")
		assert.ErrorIs(t, err, errUnbounded, query)
	}
}

func TestQuoteValue(t *testing.T) {
	assert.Equal(t, `"a\"b\\c"`, quoteValue(`a"b\c`))
	assert.Equal(t, `"Bug", "Task"`, quoteList([]string{"Bug", "Task"}))
}

func TestTextToADF(t *testing.T) {
	doc := textToADF("# Timeline\nfirst line\nsecond line\n\n- one\n* two\n\n```\ncode <b>\n```", "Posted by Marmot, task run 1")
	assert.Equal(t, `{"content":[{"attrs":{"level":1},"content":[{"text":"Timeline","type":"text"}],"type":"heading"},{"content":[{"text":"first line","type":"text"},{"type":"hardBreak"},{"text":"second line","type":"text"}],"type":"paragraph"},{"content":[{"content":[{"content":[{"text":"one","type":"text"}],"type":"paragraph"}],"type":"listItem"},{"content":[{"content":[{"text":"two","type":"text"}],"type":"paragraph"}],"type":"listItem"}],"type":"bulletList"},{"content":[{"text":"code \u003cb\u003e","type":"text"}],"type":"codeBlock"},{"content":[{"marks":[{"type":"em"}],"text":"Posted by Marmot, task run 1","type":"text"}],"type":"paragraph"}],"type":"doc","version":1}`, adfJSON(doc))
	back := withoutFooter(adfStringToMarkdown(adfJSON(doc)), issueFooterPrefix)
	assert.Contains(t, back, "second line")
	assert.NotContains(t, back, "Posted by Marmot")
	assert.False(t, lossyADF(adfJSON(doc)))
	assert.True(t, lossyADF(`{"type":"doc","content":[{"type":"table"}]}`))
}
