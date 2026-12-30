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
			"Status": "restarting", "ExitCode": 127, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T09:00:00Z",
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
	f.fail["/networks"] = refusal{500, "driver said password=" + canary}
	_, err := (&Source{}).Discover(t.Context(), f.config())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canary)
	assert.ErrorContains(t, err, "GET /networks: the endpoint answered 500")
}

func TestChosenLabelsAreStored(t *testing.T) {
	shown, names := splitLabels(map[string]string{"room": "attic", "other": canary}, []string{"room"})
	assert.Equal(t, map[string]string{"room": "attic"}, shown)
	assert.Equal(t, []string{"other"}, names)
}

// A filter in front of Docker may cut the values of variables off, with or without the sign.
func TestEnvNames(t *testing.T) {
	assert.Equal(t, []string{"A", "B", "C"}, envNames([]string{"C=x=y", "B=", "A", "A=2", "=odd", "", "MIIEvZZ/+x=", "bGFzdA==", "two words=x"}))
}

func TestAddressInALabel(t *testing.T) {
	for in, want := range map[string]string{
		"https://ci:" + canary + "@git.example.com/app.git":          "https://git.example.com/app.git",
		"https://" + canary + "@git.example.com/app?token=" + canary: "https://git.example.com/app",
		"https://a:p@" + canary + "@git.example.com":                 "https://git.example.com",
		"https://git.example.com/a@b":                                "https://git.example.com/a@b",
		"git@example.com:me/app":                                     "git@example.com:me/app",
		"/srv/media/compose.yaml":                                    "/srv/media/compose.yaml",
		"see http://x:y@one/a and http://z@two":                      "see http://one/a and http://two",
	} {
		assert.Equal(t, want, cleanAddressesIn(plainText(in)))
	}
}

// A label that cannot be read whole loses the address and keeps the rest.
func TestALabelKeepsWhatIsAroundItsAddresses(t *testing.T) {
	in := map[string]string{
		"shown.registry": `{"registry": "http://localhost:5000", "image": "app@sha256:0a"}`,
		"shown.compose":  "image: http://registry:5000/app@sha256:0a\nmail: ana@example.com",
		"shown.password": `{"uri": "http://u:p4 ` + canary + `@h/x", "team": "shop"}`,
	}
	shown, names := splitLabels(in, []string{"shown.registry", "shown.compose", "shown.password"})
	assert.Empty(t, names)
	assert.Equal(t, in["shown.registry"], shown["shown.registry"])
	assert.Equal(t, in["shown.compose"], shown["shown.compose"])
	assert.Equal(t, `{"uri": "", "team": "shop"}`, shown["shown.password"])
}

func TestStartError(t *testing.T) {
	for text, want := range map[string]string{
		"": "",
		`exec: "say \"` + canary + `\\word\" now": executable file not found in $PATH`:                             "its command could not be run",
		"error while mounting volume: failed to mount local volume: username=u,pass=" + canary + ": not permitted": "a mount failed",
		"Bind for 0.0.0.0:80 failed: port is already allocated":                                                    "a port it publishes is already in use",
		"a mount failed": "a mount failed",
		"new " + canary:  "Docker reported an error: run docker inspect on the host to read it",
	} {
		assert.Equal(t, want, startError(text))
	}
}

func TestPlainTextAndCap(t *testing.T) {
	assert.Equal(t, "red\tok", plainText("\x1b[31mred\tok\u202e\x07\xff"))
	assert.Equal(t, "titlelink done", plainText("\x1b]0;my shell\x07title\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\\x1b(B\rdone"))
	assert.Equal(t, "é", capText("éé", 3))
	assert.Equal(t, 10, len(capText(strings.Repeat("a", 20), 10)))
}
