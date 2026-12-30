package assistant

import (
	"strings"
	"testing"
)

// A password with a bare @ is common, as in P@ssw0rd. A model that splits the address at the first one gives the rest of the password as the host.
func TestTesterAPasswordWithAnAtIsNoHost(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`}
	tr := &transport{token: "t", api: h.api}
	for _, words := range []string{
		"connect postgres://marmot:P@ssw0rd@db.internal:5433/shop", "connect postgres://marmot:Harbour@Kestrel@db.internal/shop",
		"connect postgres://marmot:Tide@Harbour@Kestrel@db.internal/shop", "connect postgresql+asyncpg://marmot:P@ssw0rd@db.internal:5433/shop", "connect https://marmot:P@ssw0rd@db.internal/mb",
	} {
		_, after, _ := strings.Cut(words, "@")
		rest := after[:strings.LastIndex(after, "@")]
		for _, part := range strings.Split(rest, "@") {
			for _, in := range []prepareInput{
				{Source: "postgres", Host: part}, {Source: "postgres", Host: part, Port: 5433}, {Source: "postgres", Host: "db.internal", User: part},
				{Source: "postgres", Host: "db.internal", Database: part}, {Source: "snowflake", Account: part}, {Source: "metabase", Host: "https://" + part},
			} {
				pages, fixed := h.svc.prepare(t.Context(), tr, in, words)
				say := string(fixed)
				for _, p := range pages {
					if strings.Contains(p.path+p.label, part) {
						t.Errorf("%q, given %+v: %q, %s", words, in, p.label, p.path)
					}
				}
				if strings.Contains(say, part) {
					t.Errorf("%q: the model hears %q", words, say)
				}
			}
		}
	}
}
