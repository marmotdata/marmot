package tailscale

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/status"
)

// checkFrom has the plugin check next against now, with a Tailscale that accepts everything.
func checkFrom(t *testing.T, now, next string) (obj, string) {
	t.Helper()
	f := newFake(t)
	f.policy = now
	return read(t, f, toolCheck, obj{"policy": next})
}

func text(v any) string { data, _ := json.Marshal(v); return string(data) }

// Tailscale documents that a file without the section acls allows everything, and one with an empty section allows nothing.
func TestAttackLeavingOutACLsOpensTheTailnet(t *testing.T) {
	t.Run("from closed to open", func(t *testing.T) {
		out, summary := checkFrom(t, `{"acls": []}`, `{}`)
		assert.NotContains(t, summary, "changes no rule", "%s", text(out))
	})
	t.Run("from rules to open", func(t *testing.T) {
		out, _ := checkFrom(t, `{"acls": [{"action": "accept", "src": ["ada@example.com"], "dst": ["tag:server:22"]}]}`, `{}`)
		assert.NotContains(t, text(out), "no device could reach another")
	})
	t.Run("in the catalog", func(t *testing.T) {
		f := newFake(t)
		f.policy = `{}`
		open, _, err := run(t, f)
		require.NoError(t, err)
		f.policy = `{"acls": []}`
		closed, _, err := run(t, f)
		require.NoError(t, err)
		assert.NotEqual(t, closed[policyMRN].Metadata, open[policyMRN].Metadata, "everything allowed and nothing allowed look the same")
	})
}

// Tailscale documents that the operations of an IP set are processed in order.
func TestAttackOrderOfAnIPSet(t *testing.T) {
	const file = `{"ipsets": {"ipset:prod": [%s]}, "acls": [{"action": "accept", "src": ["*"], "dst": ["ipset:prod:*"]}]}`
	out, summary := checkFrom(t, fmt.Sprintf(file, `"add 192.0.2.0/24", "remove 192.0.2.33"`), fmt.Sprintf(file, `"remove 192.0.2.33", "add 192.0.2.0/24"`))
	assert.NotContains(t, summary, "changes no rule", "%s", text(out))
}

// A new member of a group gets everything the group has, and the summary is what people read.
func TestAttackSummaryOfAWiderGroup(t *testing.T) {
	const file = `{"groups": {"group:admin": [%s]}, "acls": [{"action": "accept", "src": ["group:admin"], "dst": ["*:*"]}]}`
	_, summary := checkFrom(t, fmt.Sprintf(file, `"ada@example.com"`), fmt.Sprintf(file, `"ada@example.com", "eve@example.com"`))
	assert.NotContains(t, summary, "adds 0 rules and removes 0 rules, and nothing was changed")
}

func TestAttackLargeNumbersInSettings(t *testing.T) {
	const file = `{"grants": [{"src": ["*"], "dst": ["tag:db"], "app": {"example.com/cap/db": [{"account": %s}]}}]}`
	out, summary := checkFrom(t, fmt.Sprintf(file, "9007199254740992"), fmt.Sprintf(file, "9007199254740993"))
	assert.NotContains(t, summary, "changes no rule", "%s", text(out))
}

func TestAttackSectionWrittenTwice(t *testing.T) {
	missed := 0
	for range 400 {
		_, summary := checkFrom(t, `{"nodeAttrs": []}`, `{"nodeAttrs": [], "NodeAttrs": [{"target": ["*"], "attr": ["funnel"]}]}`)
		if strings.Contains(summary, "changes no rule") {
			missed++
		}
	}
	assert.Zero(t, missed, "of 400 checks")
}

// The README says Marmot says when a comment changed.
func TestAttackCommentChanged(t *testing.T) {
	out, _ := checkFrom(t, "{\"acls\": []} // one", "{\"acls\": []} // two")
	assert.Contains(t, text(out), "comment")
}

// Tailscale documents this answer for a tailnet that syncs its groups: it warns and refuses nothing.
func TestAttackWarningsAreNoRefusal(t *testing.T) {
	f := newFake(t)
	f.policy = `{"acls": []}`
	f.check = func(string, string) any {
		return obj{"message": "warning(s) found", "data": []obj{{"user": "group:unknown@example.com", "warnings": []string{"group is not syncing from SCIM and will be ignored by rules in the policy file"}}}}
	}
	out, summary := read(t, f, toolCheck, obj{"policy": `{"acls": []}`})
	assert.NotEqual(t, "refused", out["result"], summary)
	out, summary = read(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	assert.Equal(t, "yes", out["reach"].(obj)["allowed"], summary)
}

// Without a protocol Tailscale's test passes when either TCP or UDP is allowed.
func TestAttackReachOverUDPOnly(t *testing.T) {
	f := newFake(t)
	f.policy = `{"grants": [{"src": ["ada@example.com"], "dst": ["tag:server"], "ip": ["udp:443"]}]}`
	f.check = func(_, body string) any {
		if strings.Contains(body, `"proto":"tcp"`) {
			return dropped("ada@example.com", "100.64.0.1:443")
		}
		return nil
	}
	out, summary := read(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	if out["reach"].(obj)["allowed"] == "yes" {
		assert.Contains(t, strings.ToLower(text(out["reach"])+summary), "udp", "a web page over TCP is not allowed, and the yes doesn't say which protocol it is about")
	}
}

// Tailscale documents that the policy of the tailnet that owns a shared device decides.
func TestAttackReachToADeviceSharedIn(t *testing.T) {
	f := newFake(t)
	f.devices = append(f.devices.([]obj), f.device("nFRIEND", "friend", "friend", "linux", obj{"isExternal": true, "addresses": []string{"100.64.0.7"}}))
	out, summary := read(t, f, toolDevice, obj{"name": "friend", "from": "phone", "port": 443})
	r := out["reach"].(obj)
	assert.False(t, r["allowed"] == "yes" && r["notes"] == nil, "an unqualified yes: %s", summary)
}

func TestAttackReachToADeviceThatBlocks(t *testing.T) {
	f := newFake(t)
	f.devices.([]obj)[0]["blocksIncomingConnections"] = true
	_, summary := read(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	assert.Contains(t, summary, "refuse", "the summary says only that the policy lets it")
}

func TestAttackNoWithoutAnAnswerForTheAddress(t *testing.T) {
	f := newFake(t)
	f.policy = `{"acls": [{"action": "accept", "src": ["100.64.0.2"], "dst": ["*:*"]}]}`
	f.check = func(_, body string) any {
		if strings.Contains(body, "ada@") {
			return dropped("ada@example.com", "100.64.0.1:443")
		}
		return obj{"message": "test(s) failed", "data": []obj{{"user": "100.64.0.2", "errors": []string{"something else"}}}}
	}
	out, _ := read(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	assert.Equal(t, "unknown", out["reach"].(obj)["allowed"])
}

// Only a missing right may leave a part out. When Tailscale doesn't say which rights there are, a 401 or 404 is no missing right.
func TestAttackNoScopesReported(t *testing.T) {
	for _, path := range []string{"acl", "settings"} {
		for _, code := range []int{http.StatusUnauthorized, http.StatusNotFound} {
			t.Run(fmt.Sprintf("%s %d", path, code), func(t *testing.T) {
				f := newFake(t)
				f.scope = nil
				f.fail[path] = code
				assets, _, err := run(t, f)
				if err == nil {
					t.Errorf("the run succeeded and the policy now holds %s", text(assets[policyMRN].Metadata))
				}
			})
		}
	}
}

// A friend who shares a machine must not break the link of a machine here.
func TestAttackSharedDeviceBreaksALink(t *testing.T) {
	f := newFake(t)
	f.devices = append(f.devices.([]obj), f.device("nFRIEND", "friend", "nas", "linux", obj{"isExternal": true}))
	_, res, err := run(t, f)
	require.NoError(t, err)
	assert.Contains(t, edges(res), "mrn://asset/host/docker/nas DEPENDS_ON "+nasMRN)
}

func TestAttackCutListsSaySo(t *testing.T) {
	f := newFake(t)
	var rules []obj
	for i := range 300 {
		rules = append(rules, obj{"action": "accept", "src": []string{fmt.Sprintf("p%d@example.com", i)}, "dst": []string{"tag:server"}, "users": []string{"root"}})
	}
	f.policy = text(obj{"acls": []obj{}, "ssh": rules})
	assets, _, err := run(t, f)
	require.NoError(t, err)
	m := assets[policyMRN].Metadata
	if len(m["ssh_rules"].([]any)) < 300 {
		assert.Contains(t, text(m), "300", "100 SSH rules are left out without a word")
	}
}

// The Marmot server passes on 16 KiB of an answer and cuts the rest (internal/core/actions/actions.go, maxReadOutput). The plugin SDK refuses one above 256 KiB.
func TestAttackLargeTailnet(t *testing.T) {
	const passedOn = 16 << 10
	t.Run("health", func(t *testing.T) {
		f := newFake(t)
		var all []obj
		for i := range 5000 {
			all = append(all, f.device(fmt.Sprintf("n%dCNTRL", i), fmt.Sprintf("machine-%04d", i), fmt.Sprintf("machine-%04d", i), "linux", obj{
				"user": fmt.Sprintf("person%04d@example.com", i), "updateAvailable": true, "expires": in(5), "connectedToControl": false, "lastSeen": in(-40), "advertisedRoutes": []string{"192.0.2.0/24"},
			}))
		}
		f.devices = all
		begun := time.Now()
		_, found, err := run(t, f)
		require.NoError(t, err)
		t.Logf("run over 5000 devices: %s, %d bytes, %d edges", time.Since(begun), len(text(found)), len(found.Lineage))
		res, err := execute(t, f, toolHealth, nil)
		require.NoError(t, err)
		t.Logf("health of 5000 devices: %d bytes", len(res.Output))
		assert.LessOrEqual(t, len(res.Output), passedOn)
	})
	large := func(n int, who string) string {
		rules := []obj{}
		for i := range n {
			rules = append(rules, obj{"action": "accept", "src": []string{fmt.Sprintf("%s%d@example.com", who, i)}, "dst": []string{fmt.Sprintf("tag:s%d:443", i)}})
		}
		return text(obj{"acls": rules})
	}
	t.Run("warnings of a large change", func(t *testing.T) {
		f := newFake(t)
		f.policy = large(500, "a")
		res, err := execute(t, f, toolCheck, obj{"policy": large(500, "b")})
		require.NoError(t, err)
		t.Logf("change of 500 rules: %d bytes, warnings start at %d", len(res.Output), strings.Index(string(res.Output), `"warnings"`))
		assert.Less(t, strings.Index(string(res.Output), `"warnings"`), passedOn, "the server cuts the warnings off")
	})
	t.Run("above what the SDK allows", func(t *testing.T) {
		f := newFake(t)
		f.policy = large(8000, "a")
		res, err := execute(t, f, toolCheck, obj{"policy": `{"acls": []}`})
		require.NoError(t, err)
		t.Logf("removing 8000 rules: %d bytes", len(res.Output))
		assert.Less(t, len(res.Output), 256<<10)
	})
}

// What held: each breaks off a run or a check halfway, and none may read as an empty tailnet, a yes or an accepted policy.
func TestAttackAnswersThatAreNone(t *testing.T) {
	const page = "<html>Sign in to the hotel network</html>"
	for _, path := range []string{"oauth/token", "devices", "acl", "settings", "acl/validate"} {
		for name, serve := range map[string]http.HandlerFunc{
			"page": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(page)) },
			"cut off": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "500")
				_, _ = w.Write([]byte(`{"acls": [], `))
			},
			"401": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) },
			"404": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) },
			"429": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) },
			"500": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		} {
			t.Run(path+" "+name, func(t *testing.T) {
				f := newFake(t)
				real := f.Config.Handler
				f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/"+path) {
						serve(w, r)
						return
					}
					real.ServeHTTP(w, r)
				})
				if path != "acl/validate" {
					_, _, err := run(t, f)
					require.Error(t, err)
					t.Log("run: " + err.Error())
				}
				_, err := execute(t, f, toolCheck, obj{"policy": homePolicy})
				if path != "devices" {
					require.Error(t, err)
					t.Log("check: " + err.Error() + " " + status.Code(err).String())
				}
			})
		}
	}
}

func TestAttackHangHalfway(t *testing.T) {
	f := newFake(t)
	real := f.Config.Handler
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acl") {
			<-r.Context().Done()
			return
		}
		real.ServeHTTP(w, r)
	})
	config, err := parseConfig(f.config())
	require.NoError(t, err)
	c, err := connect(t.Context(), config, 300*time.Millisecond)
	require.NoError(t, err)
	defer c.close()
	_, err = discover(t.Context(), c, config)
	require.EqualError(t, err, "Tailscale did not answer in time")
}

func TestAttackHostNames(t *testing.T) {
	f := newFake(t)
	var all []obj
	for i, host := range []string{"a/b", "x@y", `"quoted"`, "🎊 free form 🎊", "..", " ", "mrn://asset/host/docker/nas", strings.Repeat("z", 5000), "\u202egpj", "tab\there"} {
		all = append(all, f.device(fmt.Sprintf("n%d", i), "d", host, "linux", nil))
	}
	f.devices = all
	_, res, err := run(t, f)
	require.NoError(t, err)
	for _, e := range res.Lineage {
		assert.NotContains(t, strings.TrimPrefix(e.Source, "mrn://"), "//")
		assert.Len(t, strings.Split(strings.TrimPrefix(e.Source, "mrn://"), "/"), 4, e.Source)
	}
}

// Odd but valid files, and the oldest names of things.
func TestAttackOddPolicies(t *testing.T) {
	f := newFake(t)
	for name, file := range map[string]string{
		"old capitals": `{"ACLs": [{"Action": "accept", "Users": ["*"], "Ports": ["*:*"]}], "Groups": {}, "Hosts": {}}`,
		"only grants":  `{"grants": [{"src": ["*"], "dst": ["*"], "ip": ["*"]},]}`,
		"nulls":        `{"acls": null, "groups": null, "hosts": null, "grants": [{"src": ["*"], "dst": ["*"], "ip": ["*"], "via": null, "app": null}]}`,
		"comments":     "/* a */ // b\n{ /* c */ \"acls\" /* d */ : [ /* e */ ], }\n// f",
		"postures":     `{"postures": {"posture:a": ["node:os == 'linux'"], "posture:b": {"assertions": [], "onFailure": {}}}, "acls": []}`,
	} {
		f.policy = file
		_, _, err := run(t, f)
		require.NoError(t, err, name)
		out, summary := read(t, f, toolCheck, obj{"policy": file})
		assert.Equal(t, "accepted", out["result"], name)
		assert.Contains(t, summary, "changes no rule", name)
	}
	_, err := execute(t, f, toolCheck, obj{"policy": strings.Repeat(" ", 64<<10) + "{}"})
	require.Error(t, err, "above 64 KiB")
}

// Secrets in odd places of a proposed file, with every value changed so that each is compared.
func TestAttackSecretsInAProposedPolicy(t *testing.T) {
	const c = canary
	next := `{"acls": [{"action": "` + c + `", "src": ["*"], "dst": ["*:*"], "note": "` + c + `"}],
		"ssh": [{"action": "accept", "src": ["*"], "dst": ["tag:a"], "users": ["root"], "acceptEnv": ["` + c + `"], "recorder": ["` + c + `"], "checkPeriod": "` + c + `"}],
		"sshTests": [{"src": "` + c + `"}], "tests": [{"src": "ada@example.com", "accept": ["tag:a:1"], "srcPostureAttrs": {"custom:key": "` + c + `"}}],
		"derpMap": {"` + c + `": 1}, "attrConfig": {"` + c + `": {}}, "externalTailnets": {"` + c + `": {}}, "defaultSrcPosture": ["` + c + `"], "autoApprovers": {"` + c + `": ["` + c + `"]}, "` + c + `": "` + c + `"}`
	f := newFake(t)
	for _, answer := range []any{nil, obj{"message": c, "data": []obj{{"user": c, "errors": []string{`address "` + c + `": want: Accept, got: Drop`, c}}}}} {
		f.check = func(string, string) any { return answer }
		_, _ = read(t, f, toolCheck, obj{"policy": next})
	}
	f.policy = next
	_, _, err := run(t, f)
	require.NoError(t, err)
}
