package converse

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/assistant"
)

func entryCard(text string) string {
	_, _, full := apiChange(&assistant.Action{Status: assistant.ActionPending, Display: &assistant.Display{Title: "Add the decision Refunds", Whole: true, Changes: []assistant.FieldChange{{Field: "Text", After: text}}}})
	return full
}

// Ordinary Markdown is shown as it was written, not as an escaped string in quotes.
func TestAnEntrysOrdinaryTextIsShownInPlainWords(t *testing.T) {
	for name, text := range map[string]string{
		"code in the text":   "Refunds are read from `refunds_v2`.\n\nSam and Bob decided it.",
		"ends with new line": "Refunds moved.\n\nSam and Bob decided it.\n",
		"a joined emoji":     "Refunds moved.\n\nSam and Bob decided it. \U0001F468\u200d\U0001F4BB",
	} {
		t.Run(name, func(t *testing.T) {
			got := entryCard(text)
			assert.Contains(t, got, "\nSam and Bob decided it.")
			assert.NotContains(t, got, `\x60`)
			assert.NotContains(t, got, `""`)
		})
	}
}

// What nobody would see in chat is written out, as the website does, since the entry keeps it and models read it.
func TestAnEntryShowsCharactersThatCannotBeSeen(t *testing.T) {
	for _, r := range []rune{0x034F, 0x115F, 0x2800, 0x3164, 0xFFA0, 0xE0100, 0xE01EF} {
		t.Run(fmt.Sprintf("U+%04X", r), func(t *testing.T) {
			assert.NotContains(t, entryCard("Sam decided it."+string(r)), string(r))
		})
	}
}

// Joiners and selectors that join nothing are not part of any word or emoji, and a run of them can carry a message nobody sees.
func TestAnEntryShowsRunsOfJoinersAndSelectors(t *testing.T) {
	for name, hidden := range map[string]string{
		"joiners":   "\u200c\u200d\u200c\u200c\u200d\u200d\u200c\u200d",
		"selectors": "\ufe01\ufe04\ufe07\ufe02",
	} {
		t.Run(name, func(t *testing.T) {
			assert.NotContains(t, entryCard("Sam decided it."+hidden), hidden)
		})
	}
}

// Whatever fences a text holds, the card has one block and says that they are fences.
func TestAnEntrysFencesDoNotEndItsBlock(t *testing.T) {
	for _, text := range []string{"a\n```sql\nSELECT 1\n```\n**Owner:** bob", "``\u200b`\nx", "````\nx\n````", "`` ` ```", "x\n``"} {
		got := entryCard(text)
		assert.Equal(t, 2, strings.Count(got, "```"), got)
		assert.True(t, strings.HasPrefix(got, "**Text:**\n```\n"), got)
	}
}
