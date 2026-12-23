package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/docs"
)

// assistantReads is how much of an answer Ask Marmot gives its model (maxResultRunes in internal/core/assistant).
const assistantReads = 16000

// What a row of a table is stands in its comment, so the comment of every table read is in what the assistant's model is given of the answer.
func TestTableCommentsAreInWhatTheAssistantReads(t *testing.T) {
	sentence := func(n int, end string) string {
		return strings.Repeat("Weights are net of the frame and wax. ", n/38+1)[:n] + end
	}
	page := sentence(8900, "")
	for name, c := range map[string]struct {
		tables, comment, columns, columnComment int
		// listed is a schema kept as one JSON list, as the plugins for databases keep it
		listed bool
		page   string
	}{
		"one table":                                 {1, 400, 30, 100, true, ""},
		"one with a page and a short comment":       {1, 150, 30, 200, false, page},
		"one with many columns and a short comment": {1, 150, 80, 200, false, ""},
		"two with a page each":                      {2, 400, 30, 200, true, page},
		"three with a page each":                    {3, 400, 8, 200, true, page},
		"four":                                      {4, 400, 8, 60, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var assets []*asset.Asset
			var ids []string
			for i := range c.tables {
				a := tableAsset(fmt.Sprintf("0b6f3c1e-8d0a-4c55-9a59-2b7c0c7a%04d", i), fmt.Sprintf("honey.batches_%d", i), "Table", "ClickHouse")
				a.Metadata = map[string]interface{}{"comment": sentence(c.comment, fmt.Sprintf("One row per batch and day in %d.", i))}
				a.Schema = map[string]string{}
				var list []map[string]string
				for n := range c.columns {
					column := fmt.Sprintf("column_%02d", n)
					list = append(list, map[string]string{"column_name": column, "data_type": "text", "comment": sentence(c.columnComment, "")})
					raw, err := json.Marshal(map[string]string{"type": "text", "description": sentence(c.columnComment, "")})
					require.NoError(t, err)
					a.Schema[column] = string(raw)
				}
				if c.listed {
					raw, err := json.Marshal(list)
					require.NoError(t, err)
					a.Schema = map[string]string{"columns": string(raw)}
				}
				assets, ids = append(assets, a), append(ids, a.ID)
			}
			tc := readContext(&readAssets{assets: assets})
			if c.page != "" {
				tc.docsService = pageDocs{pages: []*docs.Page{{Title: "How it is weighed", Content: &c.page}}}
			}
			text, _ := must2[FetchOutput](t)(tc.fetch(origin.WithAssistant(context.Background()), nil, FetchInput{IDs: ids}))
			read := []rune(text)
			seen := string(read[:min(len(read), assistantReads)])
			for i := range c.tables {
				assert.True(t, strings.Contains(seen, fmt.Sprintf("One row per batch and day in %d.", i)), "the comment of table %d is past the first %d of %d characters", i, assistantReads, len(read))
			}
		})
	}
}
