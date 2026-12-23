package modelconn

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const (
	bedrockUS   = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"
	bedrockEU   = "https://bedrock-mantle.eu-central-1.api.aws/anthropic"
	bedrockGov  = "https://bedrock-runtime.us-gov-west-1.amazonaws.com/openai/v1"
	ownOpenAI   = "https://api.openai.com/v1"
	openAIinEU  = "https://eu.api.openai.com/v1"
	aGateway    = "https://openrouter.ai/api/v1"
	thisMachine = "http://localhost:11434/v1"
)

func TestAWellKnownModelHasItsListPrice(t *testing.T) {
	for name, c := range map[string]struct {
		baseURL, model        string
		input, cached, output float64
	}{
		"Anthropic, no address":              {"", "claude-opus-5-6", 4, 0.2, 20},
		"Anthropic, its address":             {"https://api.anthropic.com", "claude-sonnet-5-6", 2, 0.1, 10},
		"Anthropic, a dated name":            {"", "claude-haiku-4-5-20251001", 1, 0.1, 5},
		"Anthropic, not the version before":  {"", "claude-opus-5", 5, 0.5, 25},
		"OpenAI":                             {ownOpenAI, "gpt-5.6-terra", 2, 0.2, 12},
		"OpenAI, any case":                   {"https://API.openai.com/v1/", "GPT-5.4-mini", 0.75, 0.075, 4.5},
		"Bedrock, Claude globally":           {bedrockUS, "global.anthropic.claude-opus-5-6", 4, 0.2, 20},
		"Bedrock, Claude in the US":          {bedrockUS, "us.anthropic.claude-opus-5-6", 4.4, 0.22, 22},
		"Bedrock, Claude in the EU":          {bedrockEU, "anthropic.claude-haiku-4-5-20251001-v1:0", 1.1, 0.11, 5.5},
		"Bedrock, a version without a colon": {bedrockEU, "eu.anthropic.claude-opus-4-6-v1", 5.5, 0.55, 27.5},
		"Bedrock, GPT in the US":             {bedrockUS, "us.openai.gpt-5.6-terra", 2.2, 0.22, 13.2},
		"Bedrock, Claude in India":           {"https://bedrock-runtime.ap-south-1.amazonaws.com/openai/v1", "in.anthropic.claude-sonnet-5-6", 2.2, 0.11, 11},
		"Bedrock, Nova":                      {bedrockUS, "us.amazon.nova-2-lite-v1:0", 0.33, 0.0825, 2.75},
		"Bedrock, Nova globally":             {bedrockUS, "global.amazon.nova-2-lite-v1:0", 0.3, 0.075, 2.5},
		"Bedrock, no cached price":           {bedrockUS, "openai.gpt-oss-120b-1:0", 0.15, 0, 0.6},
		"Bedrock, an instruct model":         {bedrockUS, "us.meta.llama3-3-70b-instruct-v1:0", 0.72, 0, 0.72},
	} {
		p := Connection{BaseURL: c.baseURL, Model: c.model}.Prices()
		if !assert.True(t, p.Known(), name) {
			continue
		}
		assert.Equal(t, c.input, *p.Input, name)
		assert.Equal(t, c.output, *p.Output, name)
		if c.cached == 0 {
			assert.Nil(t, p.CachedInput, name)
			continue
		}
		require.NotNil(t, p.CachedInput, name)
		assert.Equal(t, c.cached, *p.CachedInput, name)
	}
}

func TestAnUnknownPriceIsNotAPriceOfZero(t *testing.T) {
	for name, c := range map[string]Connection{
		"a model Marmot has not heard of":           {Model: "claude-opus-9"},
		"a name that only begins like one":          {BaseURL: ownOpenAI, Model: "gpt-5.4-pro"},
		"a snapshot, which may cost something else": {BaseURL: ownOpenAI, Model: "gpt-4o-2024-05-13"},
		"OpenAI in a region, which costs more":      {BaseURL: openAIinEU, Model: "gpt-5.6-terra"},
		"a gateway that charges what it likes":      {BaseURL: aGateway, Model: "gpt-5.6-terra"},
		"an address that only looks like OpenAI's":  {BaseURL: "https://api.openai.com.example.com/v1", Model: "gpt-5.6-terra"},
		"an address that only looks like Bedrock's": {BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com.example.com", Model: "openai.gpt-oss-120b"},
		"another model on Bedrock elsewhere":        {BaseURL: bedrockEU, Model: "openai.gpt-oss-120b"},
		"Claude in AWS's government regions":        {BaseURL: bedrockGov, Model: "us-gov.anthropic.claude-opus-5-5"},
		"one maker's name with another's model":     {BaseURL: bedrockUS, Model: "openai.claude-opus-5-6"},
		"a server nobody has placed":                {BaseURL: thisMachine, Model: "gpt-oss:20b"},
		"a private provider":                        {BaseURL: "https://models.example.com/v1", Model: "gpt-oss:20b", Location: LocationPrivate},
		"a hosted model behind a local address":     {BaseURL: thisMachine, Model: "gpt-oss:120b-cloud", Location: LocationLocal},
		"a provider called local by mistake":        {BaseURL: ownOpenAI, Model: "gpt-99", Location: LocationLocal},
	} {
		_, known := c.Cost(llm.TokenUsage{Input: 1000, Output: 1000})
		assert.False(t, known, name)
		assert.Nil(t, c.suggest().DefaultPrices, name)
	}
}

func TestALocalModelCostsNothing(t *testing.T) {
	c := Connection{BaseURL: thisMachine, Model: "gpt-oss:20b", Location: LocationLocal}
	cost, known := c.Cost(llm.TokenUsage{Input: 1_000_000, Output: 1_000_000})
	assert.True(t, known)
	assert.Zero(t, cost)
	assert.Equal(t, &DefaultPrices{Source: PriceLocal}, c.suggest().DefaultPrices)
}

func TestAnEnteredPriceWins(t *testing.T) {
	one, nothing := 1.0, 0.0
	usage := llm.TokenUsage{Input: 1_000_000, Output: 1_000_000, CacheRead: 500_000}
	for name, c := range map[string]Connection{
		"over a list price": {Model: "claude-haiku-5-5", InputPricePerMTok: &one, OutputPricePerMTok: &one},
		"over a local one":  {BaseURL: thisMachine, Model: "gpt-oss:20b", Location: LocationLocal, InputPricePerMTok: &one, OutputPricePerMTok: &one},
	} {
		cost, known := c.Cost(usage)
		assert.True(t, known, name)
		assert.Equal(t, 2.0, cost, name+": neither the list's cached price nor its price for long prompts is mixed in") //nolint:testifylint // exact on purpose
	}
	cost, known := Connection{Model: "claude-opus-5-6", InputPricePerMTok: &nothing, OutputPricePerMTok: &nothing}.Cost(usage)
	assert.True(t, known)
	assert.Zero(t, cost, "0 is a price as well")
	_, known = Connection{Model: "claude-opus-5-6", InputPricePerMTok: &one}.Cost(usage)
	assert.False(t, known, "half of one's own price is not filled up from the list")
}

func TestALongPromptCostsWhatTheListSays(t *testing.T) {
	haiku := Connection{Model: "claude-haiku-5-5"}
	cost, _ := haiku.Cost(llm.TokenUsage{Input: 100_000, Output: 1000})
	assert.InDelta(t, 0.0105, cost, 1e-12, "100,000 tokens are not more than 100,000")
	cost, _ = haiku.Cost(llm.TokenUsage{Input: 200_000, CacheRead: 100_000, Output: 1000})
	assert.InDelta(t, 0.05+0.005+0.0025, cost, 1e-12, "all of the call costs more, what came from the cache too")
	cost, _ = Connection{BaseURL: ownOpenAI, Model: "gpt-5.6-terra"}.Cost(llm.TokenUsage{Input: 300_000, Output: 1000})
	assert.InDelta(t, 1.2+0.018, cost, 1e-12)
}

func TestTheTableIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, table := range [][]listPrice{anthropicPrices, openAIPrices, bedrockPrices} {
		for _, p := range table {
			assert.False(t, seen[p.id], "%s is listed twice", p.id)
			seen[p.id] = true
			assert.Equal(t, p.id, nameEnd.ReplaceAllString(p.id, ""), "a name is looked up without its ending")
			assert.Positive(t, p.input, p.id)
			assert.GreaterOrEqual(t, p.output, p.input, p.id)
			assert.Less(t, p.cached, p.input, p.id)
		}
	}
}

func TestTheSuggestionCarriesTheListPrice(t *testing.T) {
	got := SuggestFor(ownOpenAI, "gpt-5.6-terra").DefaultPrices
	require.NotNil(t, got)
	assert.Equal(t, PriceList, got.Source)
	assert.Equal(t, pricesReadOn, got.ReadOn)
	assert.Nil(t, SuggestFor(aGateway, "gpt-5.6-terra").DefaultPrices)
}
