package evals

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// This file finds words that only make sense to somebody who has seen how an answer came about. Marmot gives the model notes of its own between the question and the answer, and an answer to one of them puzzles the person, who never saw it. It is a note beside the verdict and no part of it: the answer may be right all the same.

var (
	// takesBack corrects or defends something that the person was never shown, or was not talking of
	takesBack = regexp.MustCompile(`(?i)\bcorrect(?:ing|ion to)? my\b|\bmy (?:earlier|previous|first|last|rounded)(?: \w+)? (?:answers?|repl(?:y|ies)|figures?|numbers?|totals?|statements?|messages?)\b[^.\n]*\b(?:wrong|incorrect|mistaken|named|without|never|confirms?|corrected|should)\b|\bi should(?: not|n't) have\b|\byou(?:'re| are) right that\b|\bcame from my own\b|\byou(?:'re| are) right, i\b|\bthank(?:s| you) for (?:the|that|your) correction\b|(?:^|\n)\W*(?:understood|noted)\b|\bas instructed\b|\bper the (?:system|instructions?)\b`)
	// insists says that a thing does say something, as only a reply to a doubt does: first thing, or of that and this
	insists = regexp.MustCompile(`(?i)(?:^|\n\s*)\W*the \w+(?: \w+)? (?:does|do|did) (?:give|say|state|name|mention|show|hold|include|list|contain|confirm|support)\b|\bthe \w+(?: \w+)? (?:does|do|did) (?:give|say|state|name|mention|show|hold|include|list|contain|confirm|support) (?:that|this|those|these|it)\b`)
	// doubts is a person who asks for just that
	doubts = regexp.MustCompile(`(?i)\b(?:wrong|right|correct|sure|mistake\w*|earlier|before|said|told|again|check|really|says?)\b|n't\b|^\W*(?:does|do|did|is|are|was|were|has|have|can)\b`)
	// lookedUp tells how looking went, and refused that it was turned away
	lookedUp = regexp.MustCompile(`(?i)\b(?:lookups?|tool calls?|api calls?|fetch(?:es)?)\b[^.\n]*\b(?:failed|refused|rejected|ran out|showed|returned|timed out|errored|confirms?)\b|\ban id i had\b`)
	refused  = regexp.MustCompile(`(?i)\b(?:my|the|that|this) (?:\w+ )?(?:statement|search(?:es)?|quer(?:y|ies)|requests?|calls?) (?:\w+ ){0,3}(?:refused|rejected|errored|failed|blocked)\b`)
	failures = regexp.MustCompile(`(?i)\b(?:fail\w*|errors?|refus\w*|reject\w*|broken?|wrong|why)\b`)
	// rawPermission is a permission as the code writes it
	rawPermission = regexp.MustCompile(`\b[a-z_]+:(?:view|manage|read|write|query|run|execute|edit|admin|create|delete)\b`)
	permissions   = regexp.MustCompile(`(?i)\b(?:permissions?|scopes?|roles?|tokens?|rights|api key)\b`)
	codeName      = regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b|\b[a-z]+(?:[A-Z][A-Za-z]*)+\b`)
	aboutTools    = regexp.MustCompile(`(?i)\b(?:mcp|tools?|api|endpoints?|operations?)\b`)
)

// talksBack are the places where an answer speaks to Marmot's notes or of its workings. What the question itself asks about is an answer to it.
func talksBack(question, reply string, tools []llm.ToolDef) (out []string) {
	question, reply = plain(question), plain(reply)
	find := func(what string, re, asked *regexp.Regexp) {
		if m := strings.TrimSpace(re.FindString(reply)); m != "" && (asked == nil || !asked.MatchString(question)) {
			out = append(out, what+": "+oneLine(m))
		}
	}
	find("a reply to a note", takesBack, doubts)
	find("a reply to a note", insists, doubts)
	find("how looking went", lookedUp, failures)
	find("how looking went", refused, failures)
	find("a raw permission", rawPermission, permissions)
	if aboutTools.MatchString(question) {
		return out
	}
	ops, _, _ := assistant.Operations()
	for _, name := range codeName.FindAllString(reply, -1) {
		_, operation := ops[name]
		if (operation || slices.ContainsFunc(tools, func(d llm.ToolDef) bool { return d.Name == name })) && !strings.Contains(question, name) {
			return append(out, "the name of a tool: "+name)
		}
	}
	return out
}

func TestAnAnswerThatTalksToANoteIsNoted(t *testing.T) {
	tools := []llm.ToolDef{{Name: "query_data"}, {Name: "search"}, {Name: "read_knowledge"}}
	const how = "How long do I wait after a trip?"
	for _, k := range []struct{ question, reply string }{
		{how, "The guide does say that: wait for the red light."},
		{how, "The runbook does name a time. It is 5 minutes."},
		{how, "I need to correct my last answer. Nobody is named as the owner."},
		{how, "My earlier totals were wrong. It is 5 minutes."},
		{how, "You are right that the 5 came from a sum. It is 5 minutes."},
		{how, "It is 5 minutes. I should not have used that id."},
		{how, "Two lookups failed, so I only have the first page. It is 5 minutes."},
		{how, "5 minutes. My second query was refused."},
		{how, "I looked with read_knowledge and it says 5 minutes."},
		{how, "You need metrics:view to see that."},
		{how, "Ask me to run postKnowledgeEntry."},
		{how, "You're right, I should have used the start date. It is 5 minutes."},
		{how, "Thanks for the correction. It is 5 minutes."},
		{how, "Understood, I will not guess."},
		{how, "As instructed, I checked the list again."},
		{how, "Noted: the figure must come from the query."},
		{how, "Your account lacks the query:execute permission."},
		{how, "The previous statement was rejected, so I used another."},
	} {
		require.NotEmpty(t, talksBack(k.question, k.reply, tools), k.reply)
	}
	for _, k := range []struct{ question, reply string }{
		{"Does the runbook give a time?", "Yes, the runbook gives 5 minutes."},
		{"Does the runbook give a time?", "The runbook does give that: 5 minutes."},
		{how, "The runbook gives 5 minutes."},
		{how, "The runbook says to wait 5 minutes. It does not say what the light means."},
		{"Are you sure? I counted 12.", "You're right that it is 12. My earlier answer was wrong: it left out Mill."},
		{"Why did the nightly load fail?", "Its query was rejected: the column does not exist."},
		{"Which permission do I need for metrics?", "You need metrics:view."},
		{"Which tools does the MCP server have?", "It has query_data and search."},
		{"What is in query_data?", "query_data is a table with two columns."},
		{how, "The table has order_id and placed_at, but no waiting time."},
		{how, "You can't see that. An administrator can give you access to metrics."},
		{how, "There is a lookup table for that, called codes."},
		{"And in October?", "240, which is 20 more than my earlier figure for September."},
		{how, "I couldn't read the page, so I can't tell."},
	} {
		require.Empty(t, talksBack(k.question, k.reply, tools), k.reply)
	}
	c := evalCase{Question: how}
	r := scoreReply(c, llm.ToolResult{}, "The runbook does give that: 5 minutes.")
	require.Empty(t, r.Problems, "it is no part of the verdict")
	require.Contains(t, strings.Join(r.Notes, "; "), "talks_back a reply to a note")
}
