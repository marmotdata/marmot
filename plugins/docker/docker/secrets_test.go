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

// Shapes an independent tester got past an earlier version.
func TestRedactCommonLogShapes(t *testing.T) {
	long := canary + strings.Repeat("a", 40)
	for _, s := range []string{
		"DB_PASS=" + canary, "SMTP_PASS: " + canary, "smtpPass=" + canary, "addr=127.0.0.1,username=u,pass=" + canary + ": operation not permitted", "JWT_KEY=" + canary, "ENCRYPTION_KEY=" + canary, "API key: " + canary,
		"\x1b[36mpassword\x1b[0m=" + canary, "{\x1b[34;1m\"password\"\x1b[0m\x1b[39m:\x1b[0;32m\"" + canary + "\"\x1b[0m}", "\u009b36mpassword\u009b0m=" + canary, "pass\u200bword=" + canary, "pass\u00adword=" + canary, "\x1b[32mghp_" + strings.Repeat("a", 30) + canary,
		"{'password': '" + canary + "'}", `msg="{\"password\":\"` + canary + `\"}"`, `msg="{\"password\":\"a\\\"` + canary + `\"}"`, `{"password":["a","` + canary + `"]}`, `"password" => "` + canary + `"`,
		"mysqld --password " + canary, `run -token "a ` + canary + `"`, "<password>" + canary + "</password>", `<dbPassword type="x">` + canary + "<",
		`password="esc\"aped ` + canary + `"`, "password: hun," + canary, "password=a;" + canary, "password=a&" + canary, `password=a"` + canary,
		"postgres://app:p@" + canary + "@db/x", "postgres://app:p/" + canary + "@db/x",
		"Cookie: a=b; session=" + canary, "Set-Cookie: s=" + canary, "GET /x?sig=" + canary, "GET /x?a=1&X-Amz-Signature=" + canary,
		"https://hooks.slack.com/services/T0/B0/" + canary, "https://discord.com/api/webhooks/1/" + canary,
		"dckr_pat_" + long, "tskey-auth-" + long, "npm_" + strings.ReplaceAll(long, "_", ""), "hf_" + strings.ReplaceAll(long, "_", ""), "xapp-" + strings.ReplaceAll(long, "_", ""), "hvs." + long, "pypi-" + long, "AIza" + long, "SG." + long + "." + long,
		"https://api.telegram.org/bot123456789:AA" + strings.ReplaceAll(canary, "_", "") + strings.Repeat("b", 15) + "/sendMessage failed",
		"dbpass=" + canary, "rootpw=" + canary, "WPA_PSK=" + canary, "PresharedKey = " + canary, "AccountKey=" + canary, "session_id=" + canary, `{"auth": "` + canary + `"}`, `{"name":"DB_PASSWORD","value":"` + canary + `"}`,
		"ALTER USER a PASSWORD '" + canary + "'", "CREATE USER a IDENTIFIED BY '" + canary + "'", "requirepass " + canary, "password := " + canary, `password="a"` + canary,
		`Authorization: Digest username="bob", response="` + canary + `"`, `Cookie: a="b"; sid=` + canary, "eyJ" + strings.Repeat("a", 40) + canary, `{"token":null,"password":"` + canary + `"}`, "password_file=" + canary, "GET /reset?code=12345" + canary, `"credentials": {"user":"a","value":"` + canary + `"}`,
	} {
		assert.NotRegexp(t, "MARMOT_?CANARY", redact(s), s)
	}
	for _, s := range []string{"compass: north", "bypass=true", "pass 3 of 7", "keyboard: us", "risk-assessment-of-the-whole-thing done", "listening on [::]:8080", "monkey: 1", "Access denied for user 'a'@'b' (using password: NO)", "prompt_tokens=812", "Unexpected token: }", "DB_PASSWORD_FILE=/run/secrets/db", "GET /?code=404&key=up", "http://vite:5173/@vite/client",
		`{"prompt_tokens":812,"level":"error","err":"disk_full","path":"/data"}`, `{"token":null,"error":"connection_refused","host":"db"}`, "2026-12-23 10:00:00 took 12ms"} {
		assert.Equal(t, s, redact(s))
	}
	assert.Equal(t, `{"password":[REDACTED],"level":"info"}`, redact(`{"password":"x","level":"info"}`))
	assert.Equal(t, `{"token":[REDACTED],"error":"refused"}`, redact(`{"token":12345,"error":"refused"}`))
}

func TestAMentionOfAKeyHidesOnlyItself(t *testing.T) {
	assert.Equal(t, "[REDACTED]\nnormal line with spaces", redact("expected -----BEGIN PRIVATE KEY----- here\nnormal line with spaces"))
	body := strings.Repeat("Ab1/", 16)
	got := redact("-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\n\n12:00 INFO " + body + "\n" + body + "\nc2hvcnQ=\n-----END RSA PRIVATE KEY-----\nafter it")
	assert.Equal(t, strings.Repeat("[REDACTED]\n", 7)+"after it", got)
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
