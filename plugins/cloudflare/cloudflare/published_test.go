package cloudflare

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	publishedAPI = "https://raw.githubusercontent.com/cloudflare/api-schemas/main/openapi.json"
	// publishedCut holds the names and types the plugin's calls use, taken from Cloudflare's own description under the licence beside it.
	publishedCut = "testdata/published.json"
)

// publishedCall is what Cloudflare publishes about one call: its query keys, the permissions of which one is enough, and the fields of its result with their types.
type publishedCall struct {
	Query       []string            `json:"query"`
	Permissions []string            `json:"permissions"`
	Fields      map[string][]string `json:"fields"`
}

type schemas struct{ doc obj }

func (s schemas) deref(node obj) obj {
	for {
		ref, ok := node["$ref"].(string)
		if !ok {
			return node
		}
		var at any = s.doc
		for _, key := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			at = at.(obj)[strings.NewReplacer("~1", "/", "~0", "~").Replace(key)]
		}
		node = at.(obj)
	}
}

// fields walks a schema and notes each field with its types. A field that several variants share gets the types of all of them.
func (s schemas) fields(node obj, at string, depth int, out map[string][]string) {
	node = s.deref(node)
	if depth > 9 {
		return
	}
	if kind, ok := node["type"].(string); ok && at != "" && !slices.Contains(out[at], kind) {
		out[at] = append(out[at], kind)
		slices.Sort(out[at])
	}
	for _, group := range []string{"allOf", "anyOf", "oneOf"} {
		variants, _ := node[group].([]any)
		for _, v := range variants {
			s.fields(v.(obj), at, depth, out)
		}
	}
	if items, ok := node["items"].(obj); ok {
		s.fields(items, at+"[]", depth+1, out)
	}
	properties, _ := node["properties"].(obj)
	for name, p := range properties {
		key := strings.TrimPrefix(at+"."+name, ".")
		if _, ok := out[key]; !ok {
			out[key] = nil
		}
		s.fields(p.(obj), key, depth+1, out)
	}
}

// cut takes what the allowed calls need out of the whole description.
func cut(doc obj) map[string]publishedCall {
	s := schemas{doc}
	out := map[string]publishedCall{}
	for _, c := range allowed {
		get := doc["paths"].(obj)[c.path].(obj)["get"].(obj)
		p := publishedCall{Query: []string{}, Permissions: []string{}, Fields: map[string][]string{}}
		for _, q := range get["parameters"].([]any) {
			if q := s.deref(q.(obj)); q["in"] == "query" {
				p.Query = append(p.Query, q["name"].(string))
			}
		}
		groups, _ := get["x-api-token-group"].([]any)
		for _, g := range groups {
			p.Permissions = append(p.Permissions, g.(string))
		}
		slices.Sort(p.Query)
		slices.Sort(p.Permissions)
		all := map[string][]string{}
		s.fields(get["responses"].(obj)["200"].(obj)["content"].(obj)["application/json"].(obj)["schema"].(obj), "", 0, all)
		for name, types := range all {
			if slices.ContainsFunc(c.fields, func(f string) bool {
				return name == f || strings.HasPrefix(f, name+".") || strings.HasPrefix(f, name+"[")
			}) {
				p.Fields[name] = types
			}
		}
		out[c.path] = p
	}
	return out
}

func readCut(t *testing.T) map[string]publishedCall {
	t.Helper()
	data, err := os.ReadFile(publishedCut)
	require.NoError(t, err)
	var out map[string]publishedCall
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

// TestPublishedAPI downloads Cloudflare's description from GitHub when MARMOT_CLOUDFLARE_PUBLISHED_API is set, and says what changed since the cut was taken. With the value "write" it takes a new cut.
func TestPublishedAPI(t *testing.T) {
	mode := os.Getenv("MARMOT_CLOUDFLARE_PUBLISHED_API")
	if mode == "" {
		t.Skip("set MARMOT_CLOUDFLARE_PUBLISHED_API=1 to compare with the description Cloudflare publishes today")
	}
	client := http.Client{Timeout: 5 * time.Minute}
	res, err := client.Get(publishedAPI)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var doc obj
	require.NoError(t, json.NewDecoder(io.LimitReader(res.Body, 128<<20)).Decode(&doc))
	now := cut(doc)
	if mode == "write" {
		data, err := json.MarshalIndent(now, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(publishedCut, append(data, '\n'), 0o644))
	}
	assert.Equal(t, now, readCut(t))
}

// TestCallsArePublished holds what the plugin asks for and reads, and the permissions the README names, against the cut.
func TestCallsArePublished(t *testing.T) {
	published := readCut(t)
	for _, c := range allowed {
		p, ok := published[c.path]
		if !assert.True(t, ok, c.path) {
			continue
		}
		for _, q := range c.query {
			assert.Contains(t, p.Query, q, c.path)
		}
		for _, f := range c.fields {
			assert.Contains(t, p.Fields, f, c.path)
		}
		permission := c.part.permission()
		if c.part == partZones {
			permission = "Zone Zone Read"
		}
		if c.path == groupsCall {
			permission = groupPermission
		}
		assert.Contains(t, p.Permissions, permission, c.path)
	}
}

// TestFakeAnswersAsPublished checks that the fake sends the fields the plugin reads with the types Cloudflare publishes.
func TestFakeAnswersAsPublished(t *testing.T) {
	published := readCut(t)
	for path, data := range home(t).data {
		i := slices.IndexFunc(allowed, func(c call) bool { return c.matches(path) })
		require.GreaterOrEqual(t, i, 0, path)
		types := map[string][]string{}
		raw, err := json.Marshal(obj{"result": data})
		require.NoError(t, err)
		var plain any
		require.NoError(t, json.Unmarshal(raw, &plain))
		typesOf(plain, "", types)
		for _, f := range allowed[i].fields {
			for _, got := range types[f] {
				want := published[allowed[i].path].Fields[f]
				if len(want) > 0 && got != "null" {
					if slices.Contains(want, "integer") {
						want = append(slices.Clone(want), "number")
					}
					assert.Contains(t, want, got, path+" "+f)
				}
			}
		}
	}
}

func typesOf(value any, at string, out map[string][]string) {
	kind := "null"
	switch v := value.(type) {
	case obj:
		kind = "object"
		for name, child := range v {
			typesOf(child, strings.TrimPrefix(at+"."+name, "."), out)
		}
	case []any:
		kind = "array"
		for _, child := range v {
			typesOf(child, at+"[]", out)
		}
	case string:
		kind = "string"
	case float64:
		kind = "number"
	case bool:
		kind = "boolean"
	}
	if at != "" && !slices.Contains(out[at], kind) {
		out[at] = append(out[at], kind)
	}
}
