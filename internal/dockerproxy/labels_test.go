package dockerproxy

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheCatalogLevelPassesOnlyLabelValuesThatAreStored(t *testing.T) {
	held := `{"traefik.http.middlewares.a.basicauth.users":"` + canary + `","org.opencontainers.image.source":"https://u:` + canary + `@git.example/shop?token=` + canary + `","com.docker.compose.project":"shop","org.opencontainers.image.url":"git@git.example:shop","org.opencontainers.image.title":"u:` + canary + `@git.example","com.docker.compose.project.working_dir":"https://u:a/` + canary + `@git.example/shop","com.docker.compose.project.config_files":"/srv/shop/compose.yaml,https://u:` + canary + `@git.example/b.yaml"}`
	for target, answer := range map[string]string{
		"/containers/json":     `[{"Labels":` + held + `}]`,
		"/containers/web/json": `{"Config":{"Labels":` + held + `}}`,
		"/images/json":         `[{"Labels":` + held + `}]`,
		"/networks":            `[{"Labels":` + held + `}]`,
		"/volumes":             `{"Volumes":[{"Labels":` + held + `}]}`,
	} {
		_, url, _ := start(t, LevelCatalog, says(answer))
		status, body := call(t, "GET", url+target)
		assert.Equal(t, 200, status, target)
		assert.NotContains(t, body, canary, target)
		assert.Contains(t, body, "traefik.http.middlewares.a.basicauth.users", "the plugin stores the name")
		assert.Contains(t, body, `"https://git.example/shop"`, target)
		assert.Contains(t, body, `"com.docker.compose.project":"shop"`, target)
		assert.Contains(t, body, `"git@git.example:shop"`, target)
		assert.Contains(t, body, `"/srv/shop/compose.yaml,https://git.example/b.yaml"`, target)

		_, url, _ = start(t, LevelRead, says(answer))
		_, body = call(t, "GET", url+target)
		assert.Contains(t, body, `"traefik.http.middlewares.a.basicauth.users":"`+canary+`"`, "the levels there were stay as they are")
	}
	event := `{"Type":"container","Action":"kill","Actor":{"ID":"a","Attributes":{"name":"web","signal":"15","password":"` + canary + `"}}}` + "\n"
	_, url, _ := start(t, LevelCatalog, says(event))
	_, body := call(t, "GET", url+"/events")
	assert.NotContains(t, body, canary)
	assert.Contains(t, body, `"signal":"15"`)

	// Labels of those names, which Docker mixes in with its own.
	for _, of := range []string{`"container","Action":"start"`, `"network","Action":"kill"`, `"container","Action":"kill"`, `"image","Action":"tag"`} {
		event = `{"Type":` + of + `,"Actor":{"ID":"a","Attributes":{"signal":"` + canary + `","image":"` + canary + `","name":"` + canary + `"}}}` + "\n"
		_, url, _ = start(t, LevelCatalog, says(event))
		_, body = call(t, "GET", url+"/events")
		assert.Contains(t, body, `"ID":"a"`)
		assert.NotContains(t, body, canary, of)
	}
}

func TestNoCredentialsInAStoredLabel(t *testing.T) {
	for value, want := range map[string]string{
		"https://me:PASS@host/a?token=PASS":                   "https://host/a",
		"https://PASS@host/a":                                 "https://host/a",
		"https://host/a#token=PASS":                           "https://host/a",
		"https://host/a;token=PASS":                           "https://host/a",
		"PASS@host/a":                                         "",
		"host/a?token=PASS":                                   "",
		"https://me:PASS?x@host":                              "",
		"https://me:PASS x@host":                              "",
		"https://me:PASS/a,b@host":                            "",
		"https://me:x,/PASS@host":                             "",
		"/srv/a,me:PASS@host/x":                               "",
		"//me:PASS@host/a":                                    "",
		"/x?token=PASS":                                       "",
		"git@PASS":                                            "",
		"https://host/a?t=x,PASS":                             "",
		"git@PASS@host":                                       "",
		"git@host:org/repo.git":                               "git@host:org/repo.git",
		"ssh://git@host/org/repo":                             "ssh://host/org/repo",
		"/srv/app@1/compose.yaml,/srv/b.yaml":                 "/srv/app@1/compose.yaml,/srv/b.yaml",
		"db:service_healthy:false,cache:service_started:true": "db:service_healthy:false,cache:service_started:true",
		"https://host:8443/a":                                 "https://host:8443/a",
	} {
		assert.Equal(t, want, withoutCredentials("com.docker.compose.project.config_files", value), value)
	}
	for value, want := range map[string]string{
		"https://host/a?t=x,PASS":   "https://host/a",
		"https://host/a#t=x,b=PASS": "https://host/a",
		"/srv/a,me:PASS@host/x":     "",
		"/srv/a,PASS@host/x":        "",
		"/srv/app@1":                "/srv/app@1",
	} {
		assert.Equal(t, want, withoutCredentials("org.opencontainers.image.source", value), value)
	}
}

func TestTheCatalogLevelSaysWhyThereAreNoLogs(t *testing.T) {
	f, url, _ := start(t, LevelCatalog, says(canary))
	res, err := http.Get(url + "/containers/web/logs?tail=5&stdout=1")
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	assert.Equal(t, "catalog", res.Header.Get("Marmot-Level"))
	assert.Zero(t, f.count())
}

// The plugin is a module of its own, so its list is read from its source.
func TestTheStoredLabelsAreThePluginsOwn(t *testing.T) {
	source := ""
	for _, file := range []string{"secrets.go", "changes.go"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "docker", "docker", file))
		require.NoError(t, err)
		source += string(b)
	}
	_, list, found := strings.Cut(source, "var shownLabels = []string{")
	require.True(t, found)
	list, _, _ = strings.Cut(list, "\n}")
	var want []string
	for _, item := range regexp.MustCompile(`"[^"]+"|label\w+`).FindAllString(list, -1) {
		if name, ok := strings.CutPrefix(item, "label"); ok {
			value := regexp.MustCompile(`\blabel` + name + `\s*=\s*"([^"]+)"`).FindStringSubmatch(source)
			require.NotNil(t, value, item)
			want = append(want, value[1])
			continue
		}
		want = append(want, strings.Trim(item, `"`))
	}
	assert.ElementsMatch(t, want, storedLabels)
}
