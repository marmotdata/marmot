package docker

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plantSecrets puts the canary in every place of Docker's answers where people or programs put secrets.
func plantSecrets(f *fakeDocker) {
	f.info["HttpProxy"] = "http://me:" + canary + "@proxy:3128"
	f.info["HttpsProxy"] = "http://me:" + canary + "@proxy:3128"
	f.info["Labels"] = []string{"token=" + canary}
	f.info["RegistryConfig"] = obj{"IndexConfigs": obj{"x": obj{"Name": canary}}}
	labels := func() map[string]string {
		return map[string]string{
			"traefik.http.middlewares.auth.basicauth.users": "me:" + canary,
			"homepage.widget.key":                           canary,
			labelImageSource:                                "https://ci:" + canary + "@git.example.com/app",
			"org.opencontainers.image.url":                  "https://" + canary + "@git.example.com/app?token=" + canary,
		}
	}
	f.containers = append(f.containers, container("s1", "leaky", "leaky:1", labels(), func(c obj) {
		c["Path"] = "/bin/app"
		c["Args"] = []string{"--password", canary, "--url=postgres://a:" + canary + "@db"}
		config := c["Config"].(obj)
		config["Env"] = []string{"PASSWORD=" + canary, "URL=postgres://a:" + canary + "@db", "MULTI=line\n" + canary + "=x"}
		config["Cmd"] = []string{"--password", canary}
		config["Entrypoint"] = []string{"/bin/app", canary}
		config["Healthcheck"] = obj{"Test": []string{"CMD-SHELL", "curl -H X-Key:" + canary + " localhost"}}
		config["OnBuild"] = []string{canary}
		c["State"] = obj{
			"Status": "running", "ExitCode": 127, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T09:00:00Z",
			"Error": `exec: "--url=postgres://a:` + canary + `@db": no such file: ` + canary,
			"Health": obj{"Status": "unhealthy", "FailingStreak": 4, "Log": []obj{
				{"ExitCode": 1, "Output": "older " + canary},
				{"ExitCode": 1, "Output": "sh: X-Key:" + canary + ": not found\n> Authorization: Basic " + canary + "\n{\"token\": \"" + canary + "\"}", "End": "2026-12-01T10:05:00Z"},
			}},
		}
		host := c["HostConfig"].(obj)
		host["LogConfig"] = obj{"Type": "splunk", "Config": obj{"splunk-token": canary}}
		host["Sysctls"] = obj{"x": canary}
		host["Annotations"] = obj{"x": canary}
		host["ExtraHosts"] = []string{canary}
		c["NetworkSettings"] = obj{"Networks": obj{"bridge": obj{"DriverOpts": obj{"key": canary}}}}
	}))
	f.images = append(f.images, obj{"Id": "sha256:leaky", "RepoTags": []string{"leaky:1"}, "Labels": labels(), "Config": obj{"Env": []string{"A=" + canary}}})
	f.volumes = append(f.volumes, obj{"Name": "nas", "Driver": "local", "Labels": labels(), "Options": obj{"o": "username=me,password=" + canary}, "Status": obj{"x": canary}})
	f.networks = append(f.networks, obj{"Name": "lan", "Driver": "macvlan", "Labels": labels(), "Options": obj{"key": canary}, "IPAM": obj{"Options": obj{"x": canary}}})
}

func TestNoSecretInTheCatalog(t *testing.T) {
	f := home(t)
	plantSecrets(f)
	res := discoverFake(t, f)
	data, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	for _, want := range []string{`"PASSWORD"`, `"homepage.widget.key"`, `"MULTI"`} {
		assert.Contains(t, string(data), want, "the name is kept")
	}
}

func TestNoSecretInErrors(t *testing.T) {
	f := newFake(t)
	f.fail["/networks"] = apiError{status: 500, message: "driver said password=" + canary}
	_, err := (&Source{}).Discover(t.Context(), f.config())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canary)
	assert.Contains(t, err.Error(), "driver said")
}

func TestChosenLabelsAreStored(t *testing.T) {
	shown, names := splitLabels(map[string]string{"room": "attic", "other": canary}, []string{"room"})
	assert.Equal(t, map[string]string{"room": "attic"}, shown)
	assert.Equal(t, []string{"other"}, names)
}

// A filter in front of Docker may cut the values of variables off, with or without the sign.
func TestEnvNames(t *testing.T) {
	assert.Equal(t, []string{"A", "B", "C"}, envNames([]string{"C=x=y", "B=", "A", "A=2", "=odd", ""}))
}

func TestRedact(t *testing.T) {
	for _, s := range []string{
		"password=" + canary, "DB_PASSWORD: " + canary, `{"api_key": "` + canary + `"}`, `password="` + canary + ` and more"`, "X-Api-Key: " + canary,
		"Authorization: Basic " + canary, "authorization: bearer " + canary, "sent Bearer " + canary,
		"postgres://app:" + canary + "@db:5432/x", "https://" + canary + "@github.com/a/b", "GET /?token=" + canary + "&x=1", "secret='" + canary + "'",
		"-----BEGIN RSA PRIVATE KEY-----\n" + canary + "\n-----END RSA PRIVATE KEY-----", canary + "\n-----END PRIVATE KEY-----",
	} {
		assert.NotContains(t, redact(s), canary, s)
	}
	for _, s := range []string{"listening on http://0.0.0.0:8096", "user@example.com logged in", "2026-12-23T10:00:00Z INFO ready", "GET /health 200", "see https://example.com/a@b"} {
		assert.Equal(t, s, redact(s))
	}
	assert.Equal(t, "postgres://app:[REDACTED]@db:5432/x", redact("postgres://app:pw@db:5432/x"))
	assert.NotContains(t, redact("key AKIAIOSFODNN7EXAMPLE used"), "AKIA")
}

func TestWithoutCommand(t *testing.T) {
	got := withoutCommand(`exec: "app --key `+canary+`": not found; sh: `+canary+`: no`, []string{"app --key " + canary, "-c"})
	assert.Equal(t, `exec: "[command]": not found; sh: [command]: no`, got)
}

func TestStripControlAndCap(t *testing.T) {
	assert.Equal(t, "[31mred\tok", stripControl("\x1b[31mred\tok\u202e\x07\xff"))
	assert.Equal(t, "é", capText("éé", 3))
	assert.Equal(t, 10, len(capText(strings.Repeat("a", 20), 10)))
}
