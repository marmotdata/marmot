package modelconn

import (
	"math"
	"net/url"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/modelusage"
)

// pricesReadOn is the day every figure below was read from the providers' own pages. Update all of a table when you update any of it, and the day with it.
const pricesReadOn = "2026-12-23"

// listPrice is what a provider asks for a model at its standard rate, in US dollars per million tokens. A cached price of 0 means the provider lists none.
type listPrice struct {
	id                    string
	input, cached, output float64
	// long is what longer prompts cost, nil when they cost the same.
	long *modelusage.Long
	// bedrock is set when Amazon Bedrock has the model at the same price through its global endpoint and at a tenth more through any other, in every commercial region.
	bedrock bool
}

var (
	// "Above 272,000 input tokens, Long rates apply to all input and output tokens in that request."
	openAILong = &modelusage.Long{Above: 272_000, InputTimes: 2, OutputTimes: 1.5}
	haikuLong  = &modelusage.Long{Above: 100_000, InputTimes: 5, OutputTimes: 5}
)

// anthropicPrices are from https://platform.claude.com/docs/en/about-claude/pricing.
var anthropicPrices = []listPrice{
	{"claude-fable-5-2", 8, 0.20, 40, nil, true},
	{"claude-fable-5-1", 10, 0.25, 50, nil, true},
	{"claude-fable-5", 10, 1, 50, nil, true},
	{"claude-opus-5-6", 4, 0.20, 20, nil, true},
	{"claude-opus-5-5", 4, 0.20, 20, nil, true},
	{"claude-opus-5", 5, 0.50, 25, nil, true},
	{"claude-opus-4-8", 5, 0.50, 25, nil, true},
	{"claude-opus-4-7", 5, 0.50, 25, nil, true},
	{"claude-opus-4-6", 5, 0.50, 25, nil, true},
	{"claude-opus-4-5", 5, 0.50, 25, nil, true},
	{"claude-sonnet-5-6", 2, 0.10, 10, nil, true},
	{"claude-sonnet-5-5", 2, 0.10, 10, nil, true},
	{"claude-sonnet-5", 2, 0.20, 10, nil, true},
	{"claude-sonnet-4-6", 3, 0.30, 15, nil, true},
	{"claude-sonnet-4-5", 3, 0.30, 15, nil, true},
	{"claude-haiku-5-5", 0.10, 0.01, 0.50, haikuLong, true},
	{"claude-haiku-4-5", 1, 0.10, 5, nil, true},
}

// openAIPrices are the standard rates of https://developers.openai.com/api/docs/pricing.
var openAIPrices = []listPrice{
	{"gpt-6.3-astra", 8, 0.40, 40, openAILong, true},
	{"gpt-6.2-astra", 8, 0.40, 40, openAILong, true},
	{"gpt-6-astra", 10, 1, 50, openAILong, true},
	{"gpt-6.2-sol", 2, 0.10, 10, openAILong, true},
	{"gpt-6.1-sol", 2, 0.10, 10, openAILong, true},
	{"gpt-6-sol", 2, 0.20, 10, openAILong, true},
	{"gpt-6.1-terra", 1, 0.05, 5, openAILong, true},
	{"gpt-6-luna", 0.10, 0.01, 0.50, openAILong, true},
	{"gpt-5.6-sol", 5, 0.50, 30, openAILong, true},
	{"gpt-5.6-terra", 2, 0.20, 12, openAILong, true},
	{"gpt-5.6-luna", 0.20, 0.02, 1.20, openAILong, true},
	{"gpt-5.5", 5, 0.50, 30, openAILong, false},
	{"gpt-5.4", 2.50, 0.25, 15, openAILong, false},
	{"gpt-5.4-mini", 0.75, 0.075, 4.50, nil, false},
	{"gpt-5.4-nano", 0.20, 0.02, 1.25, nil, false},
	{"gpt-5.2", 1.75, 0.175, 14, nil, false},
	{"gpt-5.1", 1.25, 0.125, 10, nil, false},
	{"gpt-4.1", 2, 0.50, 8, nil, false},
	{"gpt-4.1-mini", 0.40, 0.10, 1.60, nil, false},
	{"gpt-4o", 2.50, 1.25, 10, nil, false},
	{"gpt-4o-mini", 0.15, 0.075, 0.60, nil, false},
}

// bedrockPrices are those of the other models on Amazon Bedrock in bedrockRegions, from https://aws.amazon.com/bedrock/pricing/ and the price list AWS publishes at https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonBedrock/current/us-east-1/index.json. Other regions ask more, by a share that differs between models.
var bedrockPrices = []listPrice{
	{"global.amazon.nova-2-lite", 0.30, 0.075, 2.50, nil, false},
	{"amazon.nova-2-lite", 0.33, 0.0825, 2.75, nil, false},
	{"amazon.nova-pro", 0.80, 0.20, 3.20, nil, false},
	{"amazon.nova-lite", 0.06, 0.015, 0.24, nil, false},
	{"amazon.nova-micro", 0.035, 0.00875, 0.14, nil, false},
	{"openai.gpt-oss-120b", 0.15, 0, 0.60, nil, false},
	{"openai.gpt-oss-20b", 0.07, 0, 0.30, nil, false},
	{"meta.llama3-3-70b", 0.72, 0, 0.72, nil, false},
	{"meta.llama4-maverick-17b", 0.24, 0, 0.97, nil, false},
	{"meta.llama4-scout-17b", 0.17, 0, 0.66, nil, false},
	{"mistral.mistral-large-3-675b", 0.50, 0, 1.50, nil, false},
	{"mistral.devstral-2-123b", 0.40, 0, 2, nil, false},
	// The page says 0.15 for the input of this one and the price list 0.14
	{"qwen.qwen3-next-80b-a3b", 0.15, 0, 1.20, nil, false},
	{"qwen.qwen3-coder-next", 0.50, 0, 1.20, nil, false},
	{"qwen.qwen3-coder-30b-a3b", 0.15, 0, 0.60, nil, false},
	{"qwen.qwen3-235b-a22b-2507", 0.22, 0, 0.88, nil, false},
	{"qwen.qwen3-32b", 0.15, 0, 0.60, nil, false},
	{"deepseek.v3.2", 0.62, 0, 1.85, nil, false},
	{"global.moonshotai.kimi-k3", 3, 0.30, 15, nil, false},
	{"moonshotai.kimi-k3", 3.30, 0.33, 16.50, nil, false},
	{"moonshotai.kimi-k2.5", 0.60, 0, 3, nil, false},
	{"zai.glm-5", 1, 0, 3.20, nil, false},
	{"zai.glm-4.7", 0.60, 0, 2.20, nil, false},
	{"zai.glm-4.7-flash", 0.07, 0, 0.40, nil, false},
	{"minimax.minimax-m2.5", 0.30, 0, 1.20, nil, false},
	{"nvidia.nemotron-super-3-120b", 0.15, 0, 0.65, nil, false},
	{"nvidia.nemotron-nano-3-30b", 0.06, 0, 0.24, nil, false},
}

var bedrockRegions = map[string]bool{"us-east-1": true, "us-east-2": true, "us-west-2": true}

var (
	bedrockHost = regexp.MustCompile(`^(?:bedrock-runtime\.([a-z0-9-]+)\.amazonaws\.com|bedrock-mantle\.([a-z0-9-]+)\.api\.aws)$`)
	// nameEnd is what a name may carry after the model's own: the day of a snapshot and a version, as in claude-haiku-4-5-20251001-v1:0.
	nameEnd  = regexp.MustCompile(`(-instruct)?(-20\d{6})?(-v?\d+:\d+|-v\d+)?$`)
	geoStart = regexp.MustCompile(`^(us|ca|eu|apac|in|jp|au)\.`)
)

// PriceSource says where a price nobody entered comes from.
type PriceSource string

const (
	// PriceList is the provider's own list.
	PriceList PriceSource = "list"
	// PriceLocal is a model on one's own hardware, which costs nothing.
	PriceLocal PriceSource = "local"
)

// DefaultPrices are what a model costs, in US dollars per million tokens, while none of the three prices is entered for its connection. They are left out where Marmot does not know them.
type DefaultPrices struct {
	InputPricePerMTok       float64          `json:"input_price_per_mtok"`
	OutputPricePerMTok      float64          `json:"output_price_per_mtok"`
	CachedInputPricePerMTok *float64         `json:"cached_input_price_per_mtok,omitempty"`
	LongPrompt              *modelusage.Long `json:"long_prompt,omitempty"`
	Source                  PriceSource      `json:"source" swaggertype:"string" enums:"list,local"`
	// ReadOn is the day the provider's list was read. It is left out for a local model.
	ReadOn string `json:"read_on,omitempty"`
} // @name ModelDefaultPrices

// Prices are the connection's prices, as the usage ledger takes them. Once somebody has entered any, only those count.
func (c Connection) Prices() modelusage.Prices {
	if c.InputPricePerMTok == nil && c.OutputPricePerMTok == nil && c.CachedInputPricePerMTok == nil {
		if d := defaultPrices(c.BaseURL, c.Model, c.Location); d != nil {
			return modelusage.Prices{Input: &d.InputPricePerMTok, Output: &d.OutputPricePerMTok, CachedInput: d.CachedInputPricePerMTok, Long: d.LongPrompt}
		}
	}
	return modelusage.Prices{Input: c.InputPricePerMTok, Output: c.OutputPricePerMTok, CachedInput: c.CachedInputPricePerMTok}
}

// defaultPrices are the prices of a model nobody entered any for, nil when Marmot does not know them. Only the provider's own address has its list prices, since a gateway can charge anything for the same name.
func defaultPrices(baseURL, model string, location Location) *DefaultPrices {
	if p, ok := fromList(baseURL, model); ok {
		d := &DefaultPrices{InputPricePerMTok: p.input, OutputPricePerMTok: p.output, LongPrompt: p.long, Source: PriceList, ReadOn: pricesReadOn}
		if p.cached > 0 {
			d.CachedInputPricePerMTok = &p.cached
		}
		return d
	}
	// A local address can pass requests on to a hosted model, which its name then shows
	_, why := suggestLocation(baseURL, model)
	hosted := why == ReasonHosted && strings.Contains(strings.ToLower(model), "cloud")
	if location == LocationLocal && !hosted && !hasList(baseURL) {
		return &DefaultPrices{Source: PriceLocal}
	}
	return nil
}

// providerOf is whose own API baseURL is, "" when it is nobody's Marmot has prices of. The region is Bedrock's.
func providerOf(baseURL string) (provider, region string) {
	if strings.TrimSpace(baseURL) == "" {
		return "anthropic", ""
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "api.anthropic.com":
		return "anthropic", ""
	case "api.openai.com":
		return "openai", ""
	}
	if m := bedrockHost.FindStringSubmatch(host); m != nil {
		return "bedrock", m[1] + m[2]
	}
	return "", ""
}

func hasList(baseURL string) bool {
	p, _ := providerOf(baseURL)
	return p != ""
}

func fromList(baseURL, model string) (listPrice, bool) {
	provider, region := providerOf(baseURL)
	model = strings.ToLower(strings.TrimSpace(model))
	switch provider {
	case "anthropic":
		return find(anthropicPrices, nameEnd.ReplaceAllString(model, ""))
	case "openai":
		return find(openAIPrices, model)
	case "bedrock":
		return onBedrock(region, nameEnd.ReplaceAllString(model, ""))
	}
	return listPrice{}, false
}

// onBedrock is the price of a model on Amazon Bedrock. AWS's government regions have prices of their own, which Marmot does not know.
func onBedrock(region, model string) (listPrice, bool) {
	if strings.HasPrefix(region, "us-gov-") {
		return listPrice{}, false
	}
	model = geoStart.ReplaceAllString(model, "")
	name, global := strings.CutPrefix(model, "global.")
	maker, id, _ := strings.Cut(name, ".")
	for of, table := range map[string][]listPrice{"anthropic": anthropicPrices, "openai": openAIPrices} {
		p, ok := find(table, id)
		if of != maker || !ok || !p.bedrock {
			continue
		}
		if !global {
			p.input, p.cached, p.output = tenthMore(p.input), tenthMore(p.cached), tenthMore(p.output)
		}
		return p, true
	}
	if !bedrockRegions[region] {
		return listPrice{}, false
	}
	return find(bedrockPrices, model)
}

func find(table []listPrice, id string) (listPrice, bool) {
	for _, p := range table {
		if p.id == id {
			return p, true
		}
	}
	return listPrice{}, false
}

// tenthMore rounds away what a binary fraction adds, so 4 becomes 4.4 and not 4.4000000000000004.
func tenthMore(f float64) float64 { return math.Round(f*1.1*1e6) / 1e6 }
