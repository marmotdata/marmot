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

// The assistant writes its SQL from the names of the columns, so a batch of tables with a docs page each still gives those of the first, and a long description does not take the place of what a row is.
func TestABatchStillGivesColumnsAndComments(t *testing.T) {
	fill := func(n int) string { return strings.Repeat("Weights are net of the frame and wax. ", n/38+1)[:n] }
	for name, c := range map[string]struct {
		tables, page, description int
		// key is where a source keeps a table's comment
		key string
	}{
		"two with a page":                {2, 8900, 0, "comment"},
		"three with a shorter page":      {3, 6000, 0, "comment"},
		"five with a long description":   {5, 0, 2900, "comment"},
		"eight with a comment elsewhere": {8, 0, 600, "description"},
	} {
		t.Run(name, func(t *testing.T) {
			var assets []*asset.Asset
			var ids []string
			for i := range c.tables {
				a := tableAsset(fmt.Sprintf("0b6f3c1e-8d0a-4c55-9a59-2b7c0c7a%04d", i), fmt.Sprintf("honey.batches_%d", i), "Table", "ClickHouse")
				a.Metadata = map[string]interface{}{c.key: fill(150) + fmt.Sprintf("One row per batch in %d.", i)}
				if c.description > 0 {
					d := fill(c.description)
					a.UserDescription = &d
				}
				a.Schema = map[string]string{}
				for n := range 12 {
					a.Schema[fmt.Sprintf("column_%d_%02d", i, n)] = `{"type":"text","description":"` + fill(60) + `"}`
				}
				assets, ids = append(assets, a), append(ids, a.ID)
			}
			tc := readContext(&readAssets{assets: assets})
			if c.page > 0 {
				page := fill(c.page)
				tc.docsService = pageDocs{pages: []*docs.Page{{Title: "How it is weighed", Content: &page}}}
			}
			text, _ := must2[FetchOutput](t)(tc.fetch(origin.WithAssistant(context.Background()), nil, FetchInput{IDs: ids}))
			read := []rune(text)
			seen := string(read[:min(len(read), assistantReads)])
			comments := 0
			for i := range c.tables {
				if strings.Contains(seen, fmt.Sprintf("One row per batch in %d.", i)) {
					comments++
				}
			}
			assert.Positive(t, comments, "no table's comment is in what is read")
			if c.page > 0 {
				assert.Contains(t, seen, "column_0_00", "no column of the first table is in what is read")
			}
		})
	}
}

// A summary, a description and a page take their share of a table's room together, so the columns are still there when a table has all three.
func TestABatchOfWellDescribedTablesStillGivesColumns(t *testing.T) {
	fill := func(n int) string { return strings.Repeat("Weights are net of the frame and wax. ", n/38+1)[:n] }
	var assets []*asset.Asset
	var ids []string
	summary, description, page := fill(600), fill(600), fill(1500)
	for i := range 5 {
		a := tableAsset(fmt.Sprintf("0b6f3c1e-8d0a-4c55-9a59-2b7c0c7a%04d", i), fmt.Sprintf("honey.batches_%d", i), "Table", "ClickHouse")
		a.Metadata = map[string]interface{}{"comment": fill(400)}
		a.UserDescription, a.Description = &summary, &description
		a.Schema = map[string]string{}
		for n := range 12 {
			a.Schema[fmt.Sprintf("column_%d_%02d", i, n)] = `{"type":"text","description":"` + fill(60) + `"}`
		}
		assets, ids = append(assets, a), append(ids, a.ID)
	}
	tc := readContext(&readAssets{assets: assets})
	tc.docsService = pageDocs{pages: []*docs.Page{{Title: "How it is weighed", Content: &page}}}
	text, _ := must2[FetchOutput](t)(tc.fetch(origin.WithAssistant(context.Background()), nil, FetchInput{IDs: ids}))
	for i := range assets {
		assert.True(t, strings.Contains(text, fmt.Sprintf("column_%d_00", i)), "no column of table %d is in what is read", i)
	}
}

// A summary that takes all the room for what people wrote leaves none for the description after it, and the columns still show.
func TestALongSummaryAndDescriptionLeaveRoomForTheColumns(t *testing.T) {
	long := strings.Repeat("Weights are net of the frame. ", 100)
	var assets []*asset.Asset
	var ids []string
	for i := range 8 {
		a := tableAsset(fmt.Sprintf("0b6f3c1e-8d0a-4c55-9a59-2b7c0c7a%04d", i), fmt.Sprintf("honey.batches_%d", i), "Table", "ClickHouse")
		a.UserDescription, a.Description = &long, &long
		a.Schema = map[string]string{fmt.Sprintf("column_%d", i): `{"type":"text"}`}
		assets, ids = append(assets, a), append(ids, a.ID)
	}
	tc := readContext(&readAssets{assets: assets})
	text, _ := must2[FetchOutput](t)(tc.fetch(origin.WithAssistant(context.Background()), nil, FetchInput{IDs: ids}))
	assert.LessOrEqual(t, len([]rune(text)), assistantReads)
	for i := range 8 {
		assert.Contains(t, text, fmt.Sprintf("- column_%d: text", i))
	}
}

// What a table's columns leave free is not wasted: two tables with a page that fits beside them give the whole page.
func TestAPageThatFitsBesideTheColumnsOfABatchIsWhole(t *testing.T) {
	page := strings.Repeat("Weights are net of the frame and wax. ", 100) + "Returned jars count twice."
	var assets []*asset.Asset
	var ids []string
	for i := range 2 {
		a := tableAsset(fmt.Sprintf("0b6f3c1e-8d0a-4c55-9a59-2b7c0c7a%04d", i), fmt.Sprintf("honey.batches_%d", i), "Table", "ClickHouse")
		a.Schema = map[string]string{"batch_id": `{"type":"integer"}`, "weight": `{"type":"numeric"}`}
		assets, ids = append(assets, a), append(ids, a.ID)
	}
	tc := readContext(&readAssets{assets: assets})
	tc.docsService = pageDocs{pages: []*docs.Page{{Title: "How it is weighed", Content: &page}}}
	text, _ := must2[FetchOutput](t)(tc.fetch(origin.WithAssistant(context.Background()), nil, FetchInput{IDs: ids}))
	assert.Equal(t, 2, strings.Count(text, "Returned jars count twice."), "the pages are cut in an answer of %d characters, of %d the assistant reads", len([]rune(text)), assistantReads)
}
