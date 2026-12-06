package markdown

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDocument(t *testing.T) {
	t.Run("frontmatter, CRLF and a byte order mark", func(t *testing.T) {
		doc, err := parseDocument("\ufeff---\r\nkind: runbook\r\ntags: [a]\r\n---\r\n# Title\r\n\r\nFirst line\r\nsecond line.\r\n\r\nMore.\r\n")
		require.NoError(t, err)
		assert.Equal(t, "runbook", doc.frontmatter["kind"])
		assert.Equal(t, "Title", doc.title)
		assert.Equal(t, "First line second line.", doc.summary)
		assert.True(t, strings.HasPrefix(doc.body, "# Title\n"))
	})
	t.Run("no frontmatter", func(t *testing.T) {
		doc, err := parseDocument("# Only a body\n")
		require.NoError(t, err)
		assert.Nil(t, doc.frontmatter)
		assert.Equal(t, "# Only a body\n", doc.body)
	})
	t.Run("empty frontmatter still counts", func(t *testing.T) {
		doc, err := parseDocument("---\n---\nBody\n")
		require.NoError(t, err)
		assert.NotNil(t, doc.frontmatter)
		assert.Equal(t, "Body", doc.summary)
	})
	t.Run("closing with three dots", func(t *testing.T) {
		doc, err := parseDocument("---\nkind: fact\n...\nBody\n")
		require.NoError(t, err)
		assert.Equal(t, "fact", doc.frontmatter["kind"])
	})
	t.Run("unterminated", func(t *testing.T) {
		_, err := parseDocument("---\nkind: fact\n")
		assert.ErrorContains(t, err, "never ends")
	})
	t.Run("not a mapping", func(t *testing.T) {
		_, err := parseDocument("---\n- a\n- b\n---\n")
		assert.Error(t, err)
	})
	t.Run("a horizontal rule later is not frontmatter", func(t *testing.T) {
		doc, err := parseDocument("# T\n\n---\n\nText\n")
		require.NoError(t, err)
		assert.Nil(t, doc.frontmatter)
		assert.Equal(t, "Text", doc.summary)
	})
}

func TestTitleAndSummary(t *testing.T) {
	body := strings.Join([]string{
		"<!-- a comment",
		"spanning lines -->",
		"## Not the title",
		"# The *title*",
		"",
		"- a list item",
		"> a quote",
		"| a | table |",
		"```lua",
		"not a summary",
		"```",
		"See [[Runbooks/Kafka|the Kafka runbook]] and [docs](https://x.test) for `details`.",
		"Second line.",
		"",
		"Next paragraph.",
	}, "\n")
	title, summary := titleAndSummary(body)
	assert.Equal(t, "The title", title)
	assert.Equal(t, "See the Kafka runbook and docs for details. Second line.", summary)

	long := strings.Repeat("word ", 200)
	_, summary = titleAndSummary(long)
	assert.LessOrEqual(t, len([]rune(summary)), maxText)
	assert.True(t, strings.HasSuffix(summary, "…"))
}

func TestStripLeadingTitle(t *testing.T) {
	assert.Equal(t, "Body\n", stripLeadingTitle("\n# Title\n\nBody\n", "Title"))
	assert.Equal(t, "Intro\n# Title\n", stripLeadingTitle("Intro\n# Title\n", "Title"), "only a leading heading")
	assert.Equal(t, "# Other\n", stripLeadingTitle("# Other\n", "Title"))
}
