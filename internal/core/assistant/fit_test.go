package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// tableCard is what fetch answers for a table of n columns, with prose around them.
func tableCard(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\nTable in PostgreSQL\nmrn: mrn://asset/table/postgresql/shop.%s\n\n## Description\n> %s\n\n## Schema (%d columns)", name, name, strings.Repeat("What it is for. ", 80), n)
	for i := range n {
		fmt.Fprintf(&b, "\n- %s_col_%d: integer, A column that means something, in some words.", name, i)
	}
	b.WriteString("\n\n## Metadata\n- owner: postgres")
	return b.String()
}

// A small model fetched three tables and wrote its statement from memory, since the first two had been cut to 300 characters with most of its window free.
func TestResultsStayWholeWhileTheyFit(t *testing.T) {
	const nonce = "n1"
	chatWith := func() (*llmtest.Scripted, llm.Chat) {
		m := &llmtest.Scripted{}
		for _, id := range []string{"a", "b", "c", "d"} {
			m.Replies = append(m.Replies, calls(call(id, "fetch", map[string]any{"ids": []string{id}})))
		}
		chat, _ := m.Chat("s", "", nil, nil)
		for i := range 4 {
			turn := llm.Turn{Text: "q"}
			if i > 0 {
				id := string(rune('a' + i - 1))
				turn = llm.Turn{Results: []llm.ToolResult{{CallID: id, Content: llm.WrapData(nonce, tableCard(id, 20))}}}
			}
			if _, err := chat.Send(context.Background(), turn); err != nil {
				t.Fatal(err)
			}
		}
		return m, chat
	}

	m, chat := chatWith()
	fitResults(chat, nonce, 20_000, 32_000)
	if len(m.Trimmed) != 0 {
		t.Errorf("everything fits, but was cut: %v", m.Trimmed)
	}

	// Only what must go goes, the oldest first, and it keeps every column's name
	m, chat = chatWith()
	history, _ := chat.History()
	fitResults(chat, nonce, 1000, 1000+textTokens(string(history))-100)
	if len(m.Trimmed) != 1 || !strings.Contains(m.Trimmed["a"], "- a_col_19: integer\n") || !strings.Contains(m.Trimmed["a"], "mrn: mrn://asset/table/postgresql/shop.a") || strings.Contains(m.Trimmed["a"], "means something") {
		t.Errorf("trimmed = %v", m.Trimmed)
	}

	// With no room at all, all of them are cut and nothing loops or panics
	m, chat = chatWith()
	fitResults(chat, nonce, 9000, 8000)
	if len(m.Trimmed) != 3 {
		t.Errorf("trimmed %d results, want 3", len(m.Trimmed))
	}
	fitResults(chat, nonce, 9000, 8000)
}

func TestOutline(t *testing.T) {
	got := outline("Results 1 to 2 for \"orders\"; that's all of them.\n- orders (asset, Table) [unowned]\n  id: mrn://asset/table/postgresql/shop.public.orders\n  updated 2026-12-23\n  PostgreSQL table\n- total (asset, Table)\n  id: mrn://x\n\nNext:\n- read the top results in full: fetch {}")
	if want := "- orders (asset, Table)\n  id: mrn://asset/table/postgresql/shop.public.orders\n- total (asset, Table)\n  id: mrn://x"; got != want {
		t.Errorf("outline = %q", got)
	}
}
