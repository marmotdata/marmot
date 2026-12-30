package learned

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWhatPeopleAskItWith(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"ontology", "are you building my ontology?", "what have you learned", "What have you already learnt?", "do you learn by yourself", "knowledge graph", "do you have a knowledge-graph", "semantic layer",
		"what are you doing in the background", "What has Marmot worked out so far", "are you learning?", "what did it figure out",
		"which joins did you find that no foreign key declares?", "what joins have you found", "did you find any joins", "undeclared joins", "joins without a foreign key", "tables with no foreign key", "which tables belong together?", "what did you work out", "what have you found out so far?",
	} {
		assert.True(t, Asks(q), q)
	}
	for _, q := range []string{"orders", "how do I connect Snowflake", "machine learning features", "semantic models", "customer background checks", "e-learning courses", "layer thickness", "workout sessions", "join orders with customers", "how do I join the community", "foreign key of orders", "can you find out who owns orders", "what did you find in orders", "how do I join two tables"} {
		assert.False(t, Asks(q), q)
	}
}

func TestThePageOfAnyVersion(t *testing.T) {
	t.Parallel()
	assert.True(t, IsPage("https://marmotdata.io/docs/next/what-marmot-works-out"))
	assert.True(t, IsPage("https://marmotdata.io/docs/what-marmot-works-out/"))
	assert.False(t, IsPage("https://marmotdata.io/docs/lineage"))
}

func TestSaidInNumbers(t *testing.T) {
	t.Parallel()
	l := &Learned{
		Things: 214, Links: 172, Contained: 31, BetweenSystems: 4, Joins: Joins{Proved: 12}, Counted: 23, Replaces: 1, LastLearnedAt: &noon,
		Now: []Doing{}, Newest: []Item{
			{What: WhatJoin, Of: "orders", With: "customers", Columns: []string{"customer_id"}, ToColumns: []string{"id"}, At: noon, Standing: StandingFact},
			{What: WhatLink, Of: "a\nb", With: "c", At: noon, Standing: StandingFact},
		},
	}
	assert.Equal(t, "Marmot works out by itself, without being asked, how what is in the connected sources belongs together, which people call an ontology or a knowledge graph. Of a semantic layer it is only that part: definitions and metrics are written by people, as glossary terms and knowledge, and Marmot makes up none. "+
		"So far it has, exactly counted and of what this person may see, 214 things in the catalog and 172 links between them (among them 31 that say what is inside what and 4 that Marmot made because one thing names an address or identifier that only the other has). "+
		"It found 12 joins of tables that no source declares, by comparing their values, each told on the Schema tab of its table, and counted what 23 tables hold. People said of 1 table that another replaces it. The last of this was learned on 30 December 2026 at 12:00 UTC. "+
		"Nothing is being read or counted at this moment; it goes on with the next run of a pipeline.", l.Said())
	assert.Equal(t, []string{`Learned 30 December 2026: "orders" ("customer_id") joins "customers" ("id")`, `Learned 30 December 2026: "a\nb" names "c"`}, l.Named(strconv.Quote))
	l.Working, l.Now = true, []Doing{{Doing: Counting, Of: "shop"}, {Doing: Linking}}
	assert.NotContains(t, l.Said(), "Nothing is being")
	assert.Equal(t, []string{`Now: counting "shop"`, "Now: linking things of different systems"}, l.Named(strconv.Quote)[:2])

	assert.Contains(t, (&Learned{}).Said(), "nothing so far")
	assert.Contains(t, (&Learned{}).Said(), "Plugins page")
	assert.Contains(t, (&Learned{Working: true}).Said(), "no numbers yet")
	assert.Contains(t, (&Learned{Things: 1}).Said(), "1 thing in the catalog and 0 links")
	assert.Contains(t, (&Learned{Things: 1}).Said(), "has not counted")
}
