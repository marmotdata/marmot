package modelconn

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Location is where a connection's model runs, as someone declared it. The empty value means nobody has, and counts as external.
type Location string

const (
	// LocationLocal is a model that runs on hardware the organisation controls.
	LocationLocal Location = "local"
	// LocationPrivate is a provider under the organisation's own contract, such as its own Bedrock account or a company gateway.
	LocationPrivate Location = "private"
	// LocationExternal is anything else.
	LocationExternal Location = "external"
)

// Effective is where the model counts as running: LocationExternal unless it was declared local or private.
func (l Location) Effective() Location {
	switch l {
	case LocationLocal, LocationPrivate:
		return l
	}
	return LocationExternal
}

// lessTrusted reports whether a model at l is further from the organisation than one at than: local, then private, then external.
func (l Location) lessTrusted(than Location) bool {
	rank := map[Location]int{LocationLocal: 0, LocationPrivate: 1, LocationExternal: 2}
	return rank[l.Effective()] > rank[than.Effective()]
}

// PrivateData is whether a model may be sent personal and confidential data, as somebody chose for that connection.
type PrivateData string

const (
	// PrivateDataAllowed lets it have the data, unless a rule for the whole instance is stricter.
	PrivateDataAllowed PrivateData = "allowed"
	// PrivateDataWithheld keeps it from the model whatever the rule says, what cannot be traced included.
	PrivateDataWithheld PrivateData = "withheld"
)

// stricter reports whether p lets less through than than does: withheld, then nothing chosen, then allowed.
func (p PrivateData) stricter(than PrivateData) bool {
	rank := func(p PrivateData) int {
		switch p {
		case PrivateDataAllowed:
			return 0
		case "":
			return 1
		}
		return 2
	}
	return rank(p) > rank(than)
}

// hostedModel matches the names of models that are only ever hosted, whatever address they are reached at. gpt-oss is OpenAI's own open one, and Google's are called gemma.
var hostedModel = regexp.MustCompile(`(^|[/.:_-])(claude|gemini|grok|command-[ar]|gpt-\d|chatgpt|o[1-9](-mini|-pro)?($|[-@:]))`)

// cgnat is the range carriers and overlay networks such as Tailscale give addresses from.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// LocationReason is why an address and a model's name suggest a location.
type LocationReason string

const (
	ReasonNoBaseURL    LocationReason = "no_base_url"
	ReasonUnreadable   LocationReason = "unreadable"
	ReasonElsewhere    LocationReason = "not_your_network"
	ReasonHosted       LocationReason = "hosted_behind_local"
	ReasonThisMachine  LocationReason = "this_machine"
	ReasonPrivateRange LocationReason = "private_network"
	ReasonLocalName    LocationReason = "local_name"
	ReasonNoDomain     LocationReason = "no_domain"
)

var locationReasons = map[LocationReason]string{
	ReasonNoBaseURL:    "without a base URL Marmot calls the provider's own API",
	ReasonUnreadable:   "the address cannot be read",
	ReasonElsewhere:    "the address is not on your own network",
	ReasonHosted:       "this looks like a hosted model served through a local address",
	ReasonThisMachine:  "the address is this machine",
	ReasonPrivateRange: "the address is on a private network",
	ReasonLocalName:    "the name is on your local network",
	ReasonNoDomain:     "the name has no domain, so it is on your own network",
}

// LocationSuggestion is where a model seems to run and why, and what it costs.
type LocationSuggestion struct {
	LocationSuggested  Location       `json:"location_suggested" swaggertype:"string" enums:"local,private,external"`
	LocationReason     string         `json:"location_reason"`
	LocationReasonCode LocationReason `json:"location_reason_code" swaggertype:"string" enums:"no_base_url,unreadable,not_your_network,hosted_behind_local,this_machine,private_network,local_name,no_domain"`
	DefaultPrices      *DefaultPrices `json:"default_prices,omitempty"`
} // @name ModelLocationSuggestion

// SuggestFor is SuggestLocation with the reason also as a code. It looks only at the text and calls nothing.
func SuggestFor(baseURL, model string) LocationSuggestion {
	l, code := suggestLocation(baseURL, model)
	return LocationSuggestion{LocationSuggested: l, LocationReason: locationReasons[code], LocationReasonCode: code, DefaultPrices: defaultPrices(baseURL, model, "")}
}

// SuggestLocation guesses where a model runs from its address and name, with the reason in words. The console saves it for a model somebody adds there, beside what they chose of private data. Nothing else may set a location from it, because a local address does not show that the model runs there: a server on the same machine can pass requests on to a hosted model. It never suggests private, which no address can show.
func SuggestLocation(baseURL, model string) (Location, string) {
	l, code := suggestLocation(baseURL, model)
	return l, locationReasons[code]
}

func suggestLocation(baseURL, model string) (Location, LocationReason) {
	if strings.TrimSpace(baseURL) == "" {
		return LocationExternal, ReasonNoBaseURL
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Hostname() == "" {
		return LocationExternal, ReasonUnreadable
	}
	why := localHost(u.Hostname())
	switch {
	case why == "":
		return LocationExternal, ReasonElsewhere
	case strings.Contains(strings.ToLower(model), "cloud"), hostedModel.MatchString(strings.ToLower(model)):
		return LocationExternal, ReasonHosted
	}
	return LocationLocal, why
}

// localHost says why host is on this machine or a private network, or "" when nothing shows that it is.
func localHost(host string) LocationReason {
	host = strings.ToLower(host)
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		switch {
		case ip.IsLoopback():
			return ReasonThisMachine
		case ip.IsPrivate(), ip.IsLinkLocalUnicast(), cgnat.Contains(ip):
			return ReasonPrivateRange
		}
		return ""
	}
	// A resolver may read more in these, such as a full stop of another script
	if strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return ""
	}
	switch {
	case host == "localhost", host == "host.docker.internal":
		return ReasonThisMachine
	case strings.HasSuffix(host, ".local"):
		return ReasonLocalName
	// A bare number is an address in another notation, such as 134744072 for 8.8.8.8
	case !strings.ContainsAny(host, ".:") && host[0] >= 'a' && host[0] <= 'z':
		return ReasonNoDomain
	}
	return ""
}
