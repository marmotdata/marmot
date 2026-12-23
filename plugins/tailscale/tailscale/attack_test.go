package tailscale

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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

// Second round: against the fixes.

// Every pair of changes at once: neither may hide the other. parts are what the answer must name for a change.
func TestAttack2NoChangeHidesAnother(t *testing.T) {
	base := map[string]string{
		"acls": `[{"action": "accept", "src": ["a@example.com"], "dst": ["tag:x:1"]}]`, "grants": `[{"src": ["a@example.com"], "dst": ["tag:x"], "ip": ["*"], "app": {"example.com/c": [{"n": 1}]}}]`,
		"ssh": `[{"action": "accept", "src": ["a@example.com"], "dst": ["tag:x"], "users": ["u"]}]`, "tests": `[{"src": "a@example.com", "accept": ["tag:x:1"]}]`, "sshTests": `[]`,
		"groups": `{"group:g": ["a@example.com"]}`, "hosts": `{"h": "192.0.2.1"}`, "tagOwners": `{"tag:x": ["a@example.com"]}`, "ipsets": `{"ipset:one": ["add 192.0.2.0/24", "remove 192.0.2.33"], "ipset:two": ["add 198.51.100.1"]}`,
		"autoApprovers": `{"routes": {"192.0.2.0/24": ["tag:x"]}, "exitNode": ["tag:x"]}`, "nodeAttrs": `[]`, "postures": `{}`, "defaultSrcPosture": `[]`, "derpMap": `{}`,
	}
	changes := []struct{ section, value, names string }{
		{"acls", `[{"action": "accept", "src": ["*"], "dst": ["*:*"]}]`, "* can reach *:*"},
		{"acls", `[{"action": "accept", "src": ["a@example.com"], "dst": ["tag:x:1"], "new": 1}]`, "other settings of the rule: a@example.com can reach tag:x:1"},
		{"grants", `[{"src": ["a@example.com"], "dst": ["tag:x"], "ip": ["*"], "app": {"example.com/c": [{"n": 2}]}}]`, "other settings of the rule: a@example.com can reach tag:x on *"},
		{"ssh", `[{"action": "accept", "src": ["a@example.com"], "dst": ["tag:x"], "users": ["u"], "acceptEnv": ["*"]}]`, "other settings of the SSH rule"},
		{"tests", `[{"src": "a@example.com", "accept": ["tag:x:1"], "srcPostureAttrs": {"k": 1}}]`, "other settings of the test"},
		{"sshTests", `[1]`, "the section sshTests"}, {"groups", `{"group:g": ["a@example.com", "eve@example.com"]}`, "group:g: added eve"}, {"hosts", `{"h": "0.0.0.0/0"}`, "host h: added"},
		{"tagOwners", `{"tag:x": ["eve@example.com"]}`, "owners of tag:x"}, {"autoApprovers", `{"routes": {"192.0.2.0/24": ["tag:x"]}, "exitNode": ["tag:x"], "other": 1}`, "the section autoApprovers"},
		{"autoApprovers", `{"routes": {"0.0.0.0/0": ["tag:x"]}, "exitNode": ["tag:x"], "other": 1}`, "the section autoApprovers"},
		{"nodeAttrs", `[{"target": ["*"], "attr": ["funnel"]}]`, "the section nodeAttrs"}, {"postures", `{"posture:p": []}`, "the section postures"},
		{"defaultSrcPosture", `["posture:p"]`, "the section defaultSrcPosture"}, {"derpMap", `{"x": 1}`, "the section derpMap"}, {"brandNew", `1`, "a section this plugin doesn't know"},
		{"ipsets", `{"ipset:one": ["remove 192.0.2.33", "add 192.0.2.0/24"], "ipset:two": ["add 198.51.100.1"]}`, "ipset:one"},
	}
	file := func(with map[string]string) string {
		var parts []string
		for _, m := range []map[string]string{base, with} {
			for k, v := range m {
				if _, changed := with[k]; !changed || v == with[k] && len(m) == len(with) {
					parts = append(parts, fmt.Sprintf("%q: %s", k, v))
				}
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	now, err := parsePolicy([]byte(file(nil)))
	require.NoError(t, err)
	for _, a := range changes {
		for _, b := range changes {
			if a.section == b.section && a != b {
				continue
			}
			next, err := parsePolicy([]byte(file(map[string]string{a.section: a.value, b.section: b.value})))
			require.NoError(t, err)
			d := compare(now, next)
			assert.Contains(t, text(d), a.names, "beside %s", b.names)
			assert.NotContains(t, d.summary(), "changes no rule")
		}
	}
}

// An entry that stands twice in an IP set counts twice, because the entries are worked out in order.
func TestAttack2RepeatedEntryOfAnIPSetBesideAnother(t *testing.T) {
	const file = `{"ipsets": {"ipset:one": ["add 192.0.2.0/24", "remove 192.0.2.33"%s], "ipset:two": ["add 198.51.100.1"%s]}, "acls": []}`
	out, _ := checkFrom(t, fmt.Sprintf(file, "", ""), fmt.Sprintf(file, `, "add 192.0.2.0/24"`, `, "add 198.51.100.2"`))
	said := text(out)
	assert.True(t, strings.Contains(said, "ipset:one") || strings.Contains(said, "the section ipsets"), "192.0.2.33 is let in again and only the other set is named: %s", said)
}

// Without the section acls and with no grant either, the documented default is that everything is allowed.
func TestAttack2EmptyGrantsAndNoACLs(t *testing.T) {
	const grant = `{"grants": [{"src": ["a@example.com"], "dst": ["tag:x"], "ip": ["*"]}]}`
	out, summary := checkFrom(t, grant, `{"grants": []}`)
	assert.Contains(t, text(out["warnings"]), "acls", "nothing says that this may open the tailnet: %s", summary)
	f := newFake(t)
	f.policy = `{"acls": []}`
	closed, _, err := run(t, f)
	require.NoError(t, err)
	f.policy = `{"grants": []}`
	unclear, _, err := run(t, f)
	require.NoError(t, err)
	assert.NotEqual(t, closed[policyMRN].Metadata, unclear[policyMRN].Metadata, "the catalog says that nobody may reach anything")
}

func TestAttack2AnswersToACheck(t *testing.T) {
	f := newFake(t)
	f.policy = `{"acls": []}`
	for name, tc := range map[string]struct {
		answer any
		want   string
	}{
		"nothing": {nil, "accepted"}, "an empty object": {obj{}, "accepted"}, "a message alone": {obj{"message": canary}, "refused"}, "failed without data": {obj{"message": "test(s) failed"}, "refused"},
		"warnings and errors":             {obj{"message": "warning(s) found", "data": []obj{{"user": "a", "warnings": []string{canary}, "errors": []string{canary}}}}, "refused"},
		"warnings under another message":  {obj{"message": "test(s) failed", "data": []obj{{"user": canary, "warnings": []string{canary}}}}, "refused"},
		"errors without a message":        {obj{"data": []obj{{"user": canary, "errors": []string{canary}}}}, "refused"},
		"a warning nobody described":      {obj{"message": "warning(s) found", "data": []obj{{"user": canary, "warnings": []string{canary}}}}, "accepted"},
		"SCIM about a name not in a rule": {obj{"message": "warning(s) found", "data": []obj{{"user": canary, "warnings": []string{"group is not syncing from SCIM " + canary}}}}, "accepted"},
		"warnings without data":           {obj{"message": "warning(s) found"}, "accepted"},
	} {
		f.check = func(string, string) any { return tc.answer }
		out, _ := read(t, f, toolCheck, obj{"policy": `{"acls": []}`})
		assert.Equal(t, tc.want, out["result"], name)
		if tc.want == "accepted" && tc.answer != nil && len(tc.answer.(obj)) > 0 {
			assert.Contains(t, text(out["warnings"]), "Tailscale", name)
		}
	}
}

// Tailscale documents that two machines shared with each other can both start connections.
func TestAttack2SharedBothWays(t *testing.T) {
	f := newFake(t)
	f.devices = append(f.devices.([]obj), f.device("nFRIEND", "friend", "friend", "linux", obj{"isExternal": true, "addresses": []string{"100.64.0.7"}}))
	out, summary := read(t, f, toolDevice, obj{"name": "nas", "from": "friend", "port": 443})
	assert.NotEqual(t, "no", out["reach"].(obj)["allowed"], summary)
}

// A subnet router of a large network. The server passes on 16 KiB of an answer and 1,000 characters of a summary.
func TestAttack2RouterWithManyRoutes(t *testing.T) {
	f := newFake(t)
	var on, waiting []string
	for i := range 400 {
		on, waiting = append(on, fmt.Sprintf("10.%d.%d.0/24", i/200, i%200)), append(waiting, fmt.Sprintf("172.16.%d.%d/32", i/200, i%200))
	}
	d := f.devices.([]obj)[0]
	d["enabledRoutes"], d["advertisedRoutes"] = on, append(append([]string{}, on...), waiting...)
	res, err := execute(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	require.NoError(t, err)
	t.Logf("%d bytes, reach at %d, its sentence at %d of %d", len(res.Output), strings.Index(string(res.Output), `"reach"`), strings.Index(res.Summary, "The access policy"), len(res.Summary))
	assert.LessOrEqual(t, len(res.Output), 16<<10)
	assert.Less(t, strings.Index(res.Summary, "The access policy"), 1000, "the server cuts the answer off the summary")
}

func TestAttack2SummaryFits(t *testing.T) {
	groups := func(extra string) obj {
		g := obj{}
		for i := range 6 {
			var who []string
			for j := range 30 {
				who = append(who, fmt.Sprintf("person%d%s@example.com", j, extra))
			}
			g[fmt.Sprintf("group:g%d", i)] = who
		}
		return g
	}
	_, summary := checkFrom(t, text(obj{"acls": []obj{}, "groups": groups("a")}), text(obj{"acls": []obj{}, "groups": groups("b"), "nodeAttrs": []obj{{"target": []string{"*"}, "attr": []string{"funnel"}}}}))
	at := strings.Index(summary, "the section nodeAttrs")
	assert.True(t, at >= 0 && at < 1000, "at %d of %d: the server cuts it off without a word", at, len(summary))
}

func TestAttack2ShortIsStable(t *testing.T) {
	long := strings.Repeat("é", 5000)
	d := &difference{AddedRules: []string{long, "b"}, Names: slices.Repeat([]string{long}, 500)}
	p := policyCheck{Result: "accepted", Warnings: slices.Repeat([]string{"w"}, 100), difference: d}
	first, err := encode(p)
	require.NoError(t, err)
	second, err := encode(p)
	require.NoError(t, err)
	assert.JSONEq(t, string(first), string(second))
	assert.LessOrEqual(t, len(first), maxOutput)
	assert.Contains(t, string(first), "500 in all")
}

func TestAttack2ScopesAndRights(t *testing.T) {
	f := newFake(t)
	f.scope = nil
	assets, _, err := run(t, f)
	require.NoError(t, err)
	assert.NotContains(t, assets[policyMRN].Metadata, "not_read")
	f.fail["settings"] = http.StatusForbidden
	assets, _, err = run(t, f)
	require.NoError(t, err)
	assert.NotEmpty(t, assets[policyMRN].Metadata["rules"])
	assert.Contains(t, assets[policyMRN].Metadata["not_read"], "kept elsewhere")
	f.fail = map[string]int{"acl": http.StatusForbidden}
	f.scope = threeScopes
	_, _, err = run(t, f)
	require.Error(t, err, "a refusal although the right is there")
}

// Third round. Whatever happens to an IP set is named, beside a change of another: every list of up to 4 entries out of 3 against every other.
func TestAttack3EveryChangeOfAnIPSet(t *testing.T) {
	lists := [][]string{{}}
	for from := 0; len(lists[from]) < 4; from++ {
		for _, e := range []string{"add a", "remove b", "add c"} {
			lists = append(lists, append(slices.Clone(lists[from]), e))
		}
	}
	for _, before := range lists {
		for _, after := range lists {
			named := len(compareNames("", map[string][]string{"ipset:x": before}, map[string][]string{"ipset:x": after})) > 0
			if named == slices.Equal(before, after) {
				t.Fatalf("%v to %v: named %v", before, after, named)
			}
		}
	}
	t.Logf("%d pairs", len(lists)*len(lists))
}

func TestAttack3LongestSummaries(t *testing.T) {
	long := func(prefix string) (out []string) {
		for i := range 90 {
			out = append(out, fmt.Sprintf("%s%d %s", prefix, i, strings.Repeat("x", 500)))
		}
		return out
	}
	d := &difference{AddedRules: append(long("r"), openToAll), RemovedRules: long("s"), AddedTests: long("t"), Names: long("n"), Hidden: append([]string{"the section nodeAttrs"}, long("h")...)}
	s := "Tailscale would accept this policy. " + d.summary() + ". This was only a check"
	t.Logf("%d bytes", len(s))
	for _, part := range []string{"lets everyone reach everything", "the section nodeAttrs", "Names that change: n0"} {
		at := strings.Index(s, part)
		assert.True(t, at >= 0 && at+len(part) < 1000, part)
	}
}

func TestAttack3DeviceWithEverything(t *testing.T) {
	f := newFake(t)
	var routes, tags []string
	for i := range 3000 {
		routes, tags = append(routes, fmt.Sprintf("fd7a:115c:a1e0:b1a:0:%x:c0a8:%x/128", i, i)), append(tags, fmt.Sprintf("tag:a-rather-long-name-of-a-tag-%d", i))
	}
	d := f.devices.([]obj)[0]
	d["advertisedRoutes"], d["tags"], d["updateAvailable"], d["authorized"], d["tailnetLockError"], d["connectedToControl"], d["lastSeen"] = routes, tags, true, false, "x", false, in(-99)
	res, err := execute(t, f, toolDevice, obj{"name": "nas", "from": "phone", "port": 443})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(res.Output), maxOutput)
	assert.Less(t, len(res.Summary), 1000)
	assert.Contains(t, string(res.Output), "3000 in all")
	// The device read for the target is untouched by the shortening.
	_, whole, err := run(t, f)
	require.NoError(t, err)
	assert.Contains(t, text(whole), routes[2999])
}

// Tailscale's console converts a policy by removing the section acls and putting equivalent grants in its place (docs/reference/migrate-acls-grants), so grants without acls allow what they name and nothing else.
func TestAttack3PolicyConvertedToGrants(t *testing.T) {
	const acls = `{"acls": [{"action": "accept", "src": ["a@example.com"], "dst": ["tag:x:443"]}]}`
	const grants = `{"grants": [{"src": ["a@example.com"], "dst": ["tag:x"], "ip": ["443"]}]}`
	out, _ := checkFrom(t, acls, grants)
	assert.NotContains(t, text(out["warnings"]), "lets everyone reach everything")
	f := newFake(t)
	f.policy = grants
	assets, _, err := run(t, f)
	require.NoError(t, err)
	assert.NotContains(t, assets[policyMRN].Metadata, "rules_note")
}

// With no grant in the file either, nothing documented says that it is closed.
func TestAttack3EmptyGrantsAreUnclear(t *testing.T) {
	for _, now := range []string{`{}`, `{"acls": []}`, `{"grants": []}`} {
		out, _ := checkFrom(t, now, `{"grants": []}`)
		assert.Contains(t, text(out["warnings"]), "no section acls", now)
	}
}
