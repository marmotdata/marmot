package recognise

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const postgres = `{"plugin":"postgresql","images":["postgres","timescale/pg"],"environment":["PG_MAJOR","PGDATA"],"port":5432,"settings":{"host":"host","port":"port"}}`

func TestParseRefuses(t *testing.T) {
	_, err := Parse("postgresql", []byte(postgres))
	require.NoError(t, err)

	for what, tc := range map[string]struct{ plugin, data string }{
		"another plugin's name":        {"mysql", postgres},
		"a community plugin":           {"alice/postgresql", strings.Replace(postgres, `"postgresql"`, `"alice/postgresql"`, 1)},
		"no plugin":                    {"postgresql", `{"images":["postgres"],"port":5432,"settings":{"host":"host","port":"port"}}`},
		"a field it does not know":     {"postgresql", strings.Replace(postgres, `"port":5432`, `"port":5432,"password":"x"`, 1)},
		"a value for a setting":        {"postgresql", strings.Replace(postgres, `"host":"host"`, `"host":"host","user":"postgres"`, 1)},
		"an address as a setting":      {"postgresql", strings.Replace(postgres, `"host":"host"`, `"host":"db.example.com"`, 1)},
		"an address as a scheme":       {"postgresql", `{"plugin":"postgresql","schemes":["postgres://db"]}`},
		"a registry in an image":       {"postgresql", strings.Replace(postgres, "timescale/pg", "evil.example.com/pg", 1)},
		"a registry's port":            {"postgresql", strings.Replace(postgres, "timescale/pg", "evil:5000/pg", 1)},
		"a tag":                        {"postgresql", strings.Replace(postgres, "timescale/pg", "pg:17", 1)},
		"a pattern":                    {"postgresql", strings.Replace(postgres, "timescale/pg", "*", 1)},
		"an empty image":               {"postgresql", strings.Replace(postgres, "timescale/pg", "", 1)},
		"a variable with its value":    {"postgresql", strings.Replace(postgres, "PGDATA", "PGDATA=/x", 1)},
		"a path as a file":             {"postgresql", `{"plugin":"postgresql","files":["../.pgpass"]}`},
		"a hidden file":                {"postgresql", `{"plugin":"postgresql","files":[".pgpass"]}`},
		"a password setting":           {"postgresql", strings.Replace(postgres, `"host":"host"`, `"host":"password"`, 1)},
		"a key setting":                {"postgresql", strings.Replace(postgres, `"host":"host"`, `"host":"api_key"`, 1)},
		"half of host and port":        {"postgresql", strings.Replace(postgres, `,"port":"port"`, ``, 1)},
		"two ways to take an address":  {"postgresql", strings.Replace(postgres, `"port":"port"`, `"port":"port","url":"url"`, 1)},
		"an image without a port":      {"postgresql", strings.Replace(postgres, `"port":5432,`, ``, 1)},
		"a port out of range":          {"postgresql", strings.Replace(postgres, `5432`, `70000`, 1)},
		"nothing to recognise it by":   {"postgresql", `{"plugin":"postgresql"}`},
		"a second declaration":         {"postgresql", postgres + postgres},
		"a list of declarations":       {"postgresql", "[" + postgres + "]"},
		"something longer than a file": {"postgresql", postgres + strings.Repeat(" ", maxSize)},
	} {
		_, err := Parse(tc.plugin, []byte(tc.data))
		assert.Error(t, err, what)
	}
}

func TestMatchesImage(t *testing.T) {
	d := &Declaration{Images: []string{"postgres", "mssql/server"}}
	for ref, want := range map[string]int{
		"postgres":                   1,
		"postgres:17-alpine":         1,
		"Postgres:17":                1,
		"docker.io/library/postgres": 1,
		"registry.example.com:5000/base/postgres":                1,
		"registry.example.com:5000/base/postgres:17@sha256:0123": 1,
		"supabase/postgres:15.8":                                 1,
		"mcr.microsoft.com/mssql/server:2022-latest":             2,
		"acme/server":                           0,
		"prometheuscommunity/postgres-exporter": 0,
		"prodrigestivill/postgres-backup-local": 0,
		"postgres/exporter":                     0,
		"postgres.example.com/app":              0,
		"registry.example.com/shop:postgres":    0,
		"sha256:8f1d6c2b4a7e":                   0,
		"":                                      0,
	} {
		assert.Equal(t, want, d.MatchesImage(ref), ref)
	}
}

func TestMatchesEnvironmentNeedsEveryName(t *testing.T) {
	d := &Declaration{Environment: []string{"PG_MAJOR", "PGDATA"}}
	assert.True(t, d.MatchesEnvironment([]string{"PATH", "PGDATA", "PG_MAJOR"}))
	assert.False(t, d.MatchesEnvironment([]string{"PGDATA", "POSTGRES_PASSWORD"}))
	assert.False(t, (&Declaration{}).MatchesEnvironment([]string{"PATH"}))
}
