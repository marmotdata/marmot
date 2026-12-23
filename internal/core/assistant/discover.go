package assistant

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/query"
)

// discoverInput is what discover_link takes: Discover's own filters, and a query in Marmot's query language or plain words.
type discoverInput struct {
	Kind      string   `json:"kind"`
	Types     []string `json:"types"`
	Providers []string `json:"providers"`
	Tags      []string `json:"tags"`
	Owner     string   `json:"owner"`
	Query     string   `json:"query"`
}

// discoverKinds maps what the model may call a kind to Discover's kind parameter.
var discoverKinds = map[string]string{
	"asset": "asset", "assets": "asset", "knowledge": "asset",
	"glossary": "glossary", "glossary_term": "glossary", "term": "glossary",
	"data_product": "data_product", "product": "data_product", "team": "team",
}

// discoverLink is a link to Discover with these filters, in the form Discover reads its own URL (see readParams in routes/discover/+page.svelte), and how many things it lists when that can be counted. A query the query language cannot parse is left out, so the link never opens on an error; note says what was left out.
func discoverLink(ctx context.Context, tr *transport, me string, in discoverInput) (path string, total int, note string, err error) {
	params := url.Values{}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	types := cleanList(in.Types)
	if kind != "" {
		k, ok := discoverKinds[kind]
		if !ok {
			return "", 0, "", fmt.Errorf("kind must be one of asset, knowledge, glossary_term, data_product or team")
		}
		params.Set("kind", k)
		if kind == "knowledge" && len(types) == 0 {
			for _, k := range knowledge.Kinds() {
				types = append(types, k.Type)
			}
		}
	}
	if len(types) > 0 {
		params.Set("types", strings.Join(types, ","))
	}
	if p := cleanList(in.Providers); len(p) > 0 {
		params.Set("providers", strings.Join(p, ","))
	}
	if t := cleanList(in.Tags); len(t) > 0 {
		params.Set("tags", strings.Join(t, ","))
	}
	if o := strings.TrimSpace(in.Owner); o != "" {
		id, ok := ownerID(ctx, tr, me, o)
		if !ok {
			note = fmt.Sprintf("No team or person %q was found, so the link is not limited to an owner.", o)
		} else {
			params.Set("owner", id)
		}
	}
	q := strings.Join(strings.Fields(in.Query), " ")
	countable := true
	if q != "" {
		parsed, perr := query.NewParser().Parse(q)
		switch {
		case perr != nil || len(q) > 300 || !readable(q, parsed):
			// A broken query would open Discover on nothing, so the plain filters stand alone
			note = strings.TrimSpace(note + " The query could not be read, so the link uses only the other filters.")
		default:
			params.Set("q", q)
			countable = parsed.GetFreeText() == ""
		}
	}
	if len(params) == 0 {
		return "", 0, "", fmt.Errorf("give at least one filter or a query")
	}
	path = "/discover?" + params.Encode()
	if _, ok := cleanPath(path); !ok {
		return "", 0, "", fmt.Errorf("the filters make too long a link: use fewer")
	}
	// Word searches are not counted, so only a filtered listing gives a number
	if countable {
		total = discoverTotal(ctx, tr, params)
	}
	return path, total, note, nil
}

// unknownField is an @field the query language does not have, which the parser would otherwise take as words to look for.
var unknownField = regexp.MustCompile(`(^|[\s(])@[A-Za-z_]`)

// readable reports whether a query the parser took is one Discover will read as meant: balanced brackets and quotes, and no field it does not know.
func readable(q string, parsed *query.Query) bool {
	if strings.Count(q, "\"")%2 != 0 || strings.Count(q, "(") != strings.Count(q, ")") {
		return false
	}
	return !unknownField.MatchString(parsed.GetFreeText())
}

// discoverTotal counts what Discover will list for these filters, as the person, or 0 when it cannot tell.
func discoverTotal(ctx context.Context, tr *transport, params url.Values) int {
	s := url.Values{"limit": {"1"}, "offset": {"0"}}
	if q := params.Get("q"); q != "" {
		s.Set("q", q)
	}
	kinds := []string{"asset", "glossary", "data_product", "team"}
	if k := params.Get("kind"); k != "" {
		kinds = []string{k}
	}
	for _, k := range kinds {
		s.Add("types[]", k)
	}
	if params.Get("kind") == "" || params.Get("kind") == "asset" {
		for from, to := range map[string]string{"types": "asset_types", "providers": "providers", "tags": "tags"} {
			if v := params.Get(from); v != "" {
				s.Set(to, v)
			}
		}
	}
	if o := params.Get("owner"); o != "" {
		s.Set("owner", o)
	}
	var res struct {
		Total int `json:"total"`
	}
	if !getJSON(ctx, tr, "/api/v1/search?"+s.Encode(), &res) {
		return 0
	}
	return res.Total
}

// ownerID turns "me", an id, a username or a team's name into the id Discover's owner filter takes.
func ownerID(ctx context.Context, tr *transport, me, ref string) (string, bool) {
	if strings.EqualFold(ref, "me") {
		return me, me != ""
	}
	if _, err := uuid.Parse(ref); err == nil {
		return ref, true
	}
	var teams struct {
		Teams []namedRecord `json:"teams"`
	}
	if getJSON(ctx, tr, "/api/v1/teams?limit=200", &teams) {
		for _, t := range teams.Teams {
			if strings.EqualFold(t.Name, ref) {
				return t.ID, true
			}
		}
	}
	var users struct {
		Users []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"users"`
	}
	name := strings.TrimPrefix(ref, "@")
	if getJSON(ctx, tr, "/api/v1/users?"+url.Values{"query": {name}, "limit": {"10"}}.Encode(), &users) {
		for _, u := range users.Users {
			if strings.EqualFold(u.Username, name) {
				return u.ID, true
			}
		}
	}
	return "", false
}

// listValue keeps a filter value to what Discover's comma-separated parameters can carry.
var listValue = regexp.MustCompile(`^[^,]{1,100}$`)

func cleanList(in []string) []string {
	var out []string
	for _, v := range in {
		if v = strings.TrimSpace(v); listValue.MatchString(v) {
			out = append(out, v)
		}
	}
	return out
}

// discoverLabel is the button's label: how many it lists, when that is known.
func discoverLabel(total int) string {
	if total > 0 {
		return fmt.Sprintf("See all %d in Discover", total)
	}
	return "See all in Discover"
}

// pluginOfPath is the plugin a page is about, for its logo on a button: the plugin a new pipeline is for. A pipeline's own page names it by its id, which needs a read.
func pluginOfPath(ctx context.Context, tr *transport, path string) string {
	u, err := url.Parse(path)
	if err != nil {
		return ""
	}
	if u.Path == "/pipelines/new" {
		if p := strings.ToLower(strings.TrimSpace(u.Query().Get("plugin"))); listValue.MatchString(p) {
			return p
		}
		return ""
	}
	if id, ok := strings.CutPrefix(u.Path, consolepages.Pipelines+"/"); ok && id != "" && !strings.Contains(id, "/") {
		var s pipelineRecord
		if getJSON(ctx, tr, "/api/v1/ingestion/schedules/"+url.PathEscape(id), &s) {
			return strings.ToLower(s.PluginID)
		}
	}
	return ""
}
