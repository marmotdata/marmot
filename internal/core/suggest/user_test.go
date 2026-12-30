package suggest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheUserOfAnOfficialImageIsOffered(t *testing.T) {
	postgres := []string{"PATH", "PG_MAJOR", "PGDATA", "POSTGRES_PASSWORD"}
	maria := []string{"PATH", "MARIADB_VERSION", "MARIADB_ROOT_PASSWORD"}
	digest := "@sha256:" + strings.Repeat("a1", 32)
	for name, tc := range map[string]struct {
		image string
		env   []string
		want  any
	}{
		"postgres":                        {"postgres:17-alpine", postgres, "postgres"},
		"with no tag":                     {"postgres", postgres, "postgres"},
		"in full":                         {"docker.io/library/postgres:17" + digest, postgres, "postgres"},
		"library":                         {"library/postgres", postgres, "postgres"},
		"another database":                {"postgres:17", append([]string{"POSTGRES_DB"}, postgres...), "postgres"},
		"another user":                    {"postgres:17", append([]string{"POSTGRES_USER"}, postgres...), nil},
		"a user in a file":                {"postgres:17", append([]string{"POSTGRES_USER_FILE"}, postgres...), nil},
		"names that were not read":        {"postgres:17", nil, nil},
		"another publisher":               {"bitnami/postgresql:17", postgres, nil},
		"another publisher, same name":    {"example/postgres:17", postgres, nil},
		"another registry":                {"registry.example.com/library/postgres:17", postgres, nil},
		"postgres built on by others":     {"postgis/postgis:17-3.5", postgres, nil},
		"mariadb":                         {"mariadb:11", maria, "root"},
		"mariadb with a user":             {"mariadb:11", append([]string{"MARIADB_USER"}, maria...), nil},
		"mariadb with a user, old name":   {"mariadb:11", append([]string{"MYSQL_USER"}, maria...), nil},
		"mariadb, root from one host":     {"mariadb:11", append([]string{"MARIADB_ROOT_HOST"}, maria...), nil},
		"mysql, whose page does not tell": {"mysql:8.4", []string{"MYSQL_ROOT_PASSWORD", "MYSQL_VERSION"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			port := "5432:5432/tcp"
			if !strings.Contains(tc.image, "postg") {
				port = "3306:3306/tcp"
			}
			got := core(t).suggestions(input{
				seen:      on("nas", container{Name: "shop-db", Image: tc.image, Ports: []string{port}, Environment: tc.env}),
				pipelines: []pipeline{dockerAt("/var/run/docker.sock")},
			})
			require.Len(t, got, 1)
			assert.Equal(t, tc.want, got[0].Config["user"])
			assert.NotContains(t, got[0].Config, "password")
			assert.Equal(t, "localhost", got[0].Config["host"], "the address is still there")
		})
	}
}
