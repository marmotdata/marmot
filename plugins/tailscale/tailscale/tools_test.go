package tailscale

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func execute(t *testing.T, f *fakeTailscale, tool string, params obj) (*pluginsdk.ToolResult, error) {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(), pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:me@example.com", Origin: "task_run:1"})
	if err != nil {
		assert.NotContains(t, err.Error(), canary)
		return nil, err
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	assert.NotContains(t, string(data), "tskey-")
	assert.True(t, res.Untrusted)
	return res, nil
}

func read(t *testing.T, f *fakeTailscale, tool string, params obj) (obj, string) {
	t.Helper()
	res, err := execute(t, f, tool, params)
	require.NoError(t, err)
	var out obj
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res.Summary
}

func in(days float64) string {
	return time.Now().Add(time.Duration(days*24) * time.Hour).UTC().Format(time.RFC3339)
}

func TestManifest(t *testing.T) {
	specs := (&Source{}).Tools()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	require.Len(t, specs, 3)
	for _, s := range specs {
		assert.True(t, s.ReadOnly(), s.Name)
		_, err := (&Source{}).PlanTool(t.Context(), nil, pluginsdk.ToolRequest{Tool: s.Name})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	}
}

func TestDeviceStatus(t *testing.T) {
	f := newFake(t)
	f.devices = append(f.devices.([]obj), f.device("nOLD", "old", "attic", "linux", obj{
		"connectedToControl": false, "lastSeen": in(-40.5), "expires": in(5.5), "updateAvailable": true, "authorized": false, "tailnetLockError": canary, "advertisedRoutes": []string{"192.0.2.0/24"},
	}))
	for _, asked := range []string{"nOLD", "old", "OLD.tail1a2b3c.ts.net.", "attic"} {
		out, summary := read(t, f, toolDevice, obj{"name": asked})
		assert.Equal(t, "offline", out["state"])
		assert.Equal(t, 5.0, out["key_days_left"])
		assert.Equal(t, []any{
			"its key expires in 5 days", "it was last seen 40 days ago", "it waits for approval to join the tailnet", "tailnet lock keeps it out, because its key isn't signed",
			"routes wait for approval: 192.0.2.0/24", "Tailscale on it needs an update",
		}, out["problems"])
		assert.True(t, strings.HasPrefix(summary, "old is offline: its key expires in 5 days"), summary)
		assert.NotContains(t, out, "reach")
	}
	out, summary := read(t, f, toolDevice, obj{"name": "fd7a:115c:a1e0:0::1"})
	assert.Equal(t, "nas", out["name"])
	assert.Equal(t, "nas is online: routes wait for approval: 198.51.100.0/24", summary)

	_, err := execute(t, f, toolDevice, obj{"name": "nobody"})
	assert.Equal(t, codes.NotFound, status.Code(err))
	_, err = execute(t, f, toolDevice, obj{"name": "nas", "from": "phone"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	f.devices = []obj{f.device("n1", "a", "box", "linux", nil), f.device("n2", "b", "box", "linux", nil)}
	_, err = execute(t, f, toolDevice, obj{"name": "box"})
	require.ErrorContains(t, err, "2 devices are called \"box\": a.tail1a2b3c.ts.net, b.tail1a2b3c.ts.net")
}

func dropped(src, dst string) obj {
	return obj{"message": "test(s) failed", "data": []obj{{"user": src, "errors": []string{`address "` + dst + `": want: Accept, got: Drop`}}}}
}

func TestReach(t *testing.T) {
	f := newFake(t)
	var asked []string
	answers := map[string]any{}
	f.check = func(contentType, body string) any {
		assert.Equal(t, jsonType, contentType)
		var tests []struct {
			Src    string
			Proto  string
			Accept []string
		}
		require.NoError(t, json.Unmarshal([]byte(body), &tests), "a list of tests is checked against the policy in force")
		require.Len(t, tests, 1)
		assert.Equal(t, "tcp", tests[0].Proto, "without a protocol, UDP alone would do")
		asked = append(asked, tests[0].Src+" "+tests[0].Accept[0])
		return answers[tests[0].Src]
	}
	params := obj{"name": "nas", "from": "phone", "port": 443}

	out, summary := read(t, f, toolDevice, params)
	assert.Equal(t, obj{"from": "phone", "port": 443.0, "protocol": "tcp", "allowed": "yes", "tested_as": []any{"ada@example.com"}}, out["reach"])
	assert.Contains(t, summary, "The access policy lets phone reach it on TCP port 443")
	assert.Equal(t, []string{"ada@example.com 100.64.0.1:443"}, asked)

	answers["ada@example.com"] = dropped("ada@example.com", "100.64.0.1:443")
	out, _ = read(t, f, toolDevice, params)
	assert.Equal(t, "yes", out["reach"].(obj)["allowed"], "a rule may name the device by its address")

	answers["100.64.0.2"] = dropped("100.64.0.2", "100.64.0.1:443")
	out, summary = read(t, f, toolDevice, params)
	assert.Equal(t, "unknown", out["reach"].(obj)["allowed"], "the policy has a rule with a posture")
	assert.Contains(t, summary, "can't tell")

	f.policy = `{"acls": []}`
	out, summary = read(t, f, toolDevice, params)
	assert.Equal(t, "no", out["reach"].(obj)["allowed"])
	assert.Contains(t, summary, "doesn't let phone reach it on TCP port 443")

	answers["ada@example.com"] = obj{"message": "test(s) failed", "data": []obj{{"user": canary, "errors": []string{canary}}}}
	out, _ = read(t, f, toolDevice, params)
	assert.Equal(t, "unknown", out["reach"].(obj)["allowed"], "an answer Marmot doesn't know is no answer")

	f.scope = scopeDevices
	out, _ = read(t, f, toolDevice, params)
	assert.Equal(t, "unknown", out["reach"].(obj)["allowed"])
	assert.Contains(t, out["reach"].(obj)["notes"].([]any)[0], "lacks the scope policy_file:read")
}

func TestHealth(t *testing.T) {
	f := newFake(t)
	out, summary := read(t, f, toolHealth, nil)
	assert.Equal(t, obj{"devices": 2.0, "online": 2.0, "routes_waiting": obj{"count": 1.0, "devices": []any{obj{"name": "nas", "tags": []any{"tag:server"}, "routes": []any{"198.51.100.0/24"}}}}}, out)
	assert.Equal(t, "Of 2 devices: 1 with routes that wait for approval", summary)

	f.scope = "all"
	f.devices = []obj{
		f.device("n1", "later", "h1", "linux", obj{"expires": in(20.5)}),
		f.device("n2", "sooner", "h2", "linux", obj{"expires": in(2.5)}),
		f.device("n3", "gone", "h3", "linux", obj{"expires": in(-1.5), "connectedToControl": false, "lastSeen": in(-1.5)}),
		f.device("n4", "server", "h4", "linux", obj{"keyExpiryDisabled": true, "expires": in(-9), "connectedToControl": false, "lastSeen": in(-0.5)}),
		f.device("n5", "tablet", "h5", "iOS", obj{"connectedToControl": false, "lastSeen": in(-60.5)}),
		f.device("n6", "friend", "h6", "linux", obj{"isExternal": true, "expires": in(1), "authorized": false}),
		f.device("n7", "beyond", "h7", "linux", obj{"expires": in(31)}),
	}
	out, summary = read(t, f, toolHealth, nil)
	names := func(key string) []string {
		var all []string
		for _, d := range out[key].(obj)["devices"].([]any) {
			all = append(all, d.(obj)["name"].(string))
		}
		return all
	}
	assert.Equal(t, []string{"sooner", "later"}, names("keys_expiring"))
	assert.Equal(t, []string{"gone"}, names("keys_expired"))
	assert.Equal(t, []string{"server"}, names("servers_offline"))
	assert.Equal(t, []string{"tablet"}, names("not_seen_for_a_month"))
	assert.NotContains(t, out, "devices_waiting")
	assert.Contains(t, out["credential_warning"], "can change your tailnet (all)")
	assert.Equal(t, "Of 7 devices: 1 with an expired key, 2 with a key that expires within 30 days, 1 that look like servers and are offline, 1 not seen for a month", summary)

	out, _ = read(t, f, toolHealth, obj{"days": 7})
	assert.Equal(t, []string{"sooner"}, names("keys_expiring"))

	many := []obj{}
	for range 3000 {
		many = append(many, f.device("n"+strings.Repeat("x", len(many)%200)+string(rune('a'+len(many)%26))+time.Now().String(), "same", "h", "linux", obj{"expires": in(1)}))
	}
	f.devices = many
	out, _ = read(t, f, toolHealth, nil)
	assert.Equal(t, 3000.0, out["keys_expiring"].(obj)["count"])
	assert.GreaterOrEqual(t, len(out["keys_expiring"].(obj)["devices"].([]any)), 4)
	size, err := json.Marshal(out)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(size), maxOutput)
}

func TestCheckPolicyChange(t *testing.T) {
	f := newFake(t)
	var sent string
	f.check = func(contentType, body string) any {
		assert.Equal(t, hujsonType, contentType)
		sent = body
		return nil
	}
	out, summary := read(t, f, toolCheck, obj{"policy": homePolicy})
	assert.Equal(t, homePolicy, sent, "the text is sent as it is")
	assert.Equal(t, obj{"result": "accepted"}, out)
	assert.Equal(t, "Tailscale would accept this policy. It changes no rule. This was only a check", summary)

	next := strings.NewReplacer(
		`"dst": ["tag:server:443", "printer:631"]`, `"dst": ["tag:server:443"]`,
		`"ben@example.com"]`, `"eve@example.com"]`,
		`"192.0.2.7"`, `"192.0.2.8"`,
		`"token": "`, `"token": "new-`,
		`["autogroup:admin"]`, `["autogroup:member"]`,
		`"endUserMessage": "`, `"endUserMessage": "new `,
		`"tests": [`, `"tests": [], "old`+canary+`": [`,
	).Replace(homePolicy)
	out, summary = read(t, f, toolCheck, obj{"policy": next})
	assert.Equal(t, obj{
		"result":        "accepted",
		"added_rules":   []any{"group:family can reach tag:server:443"},
		"removed_rules": []any{"group:family can reach tag:server:443, printer:631"},
		"removed_tests": []any{"ben@example.com must reach tag:server:443 and must not reach tag:server:22"},
		"changed_names": []any{"group:family: added eve@example.com, removed ben@example.com", "host printer: added 192.0.2.8, removed 192.0.2.7", "owners of tag:server: added autogroup:member, removed autogroup:admin"},
		"changed_without_details": []any{
			"other settings of the rule: autogroup:member can reach tag:server on tcp:8096 and use example.com/cap/media", "the section postures", "a section this plugin doesn't know",
		},
		"warnings": []any{
			"The change touches groups, hosts or IP sets, so rules that stay the same reach other people or machines",
			"The change touches who may give devices a tag, and a tag brings the access of its rules", "The change removes tests, which could have caught a mistake",
			"The file has no tests, so Tailscale checked its form and not whether people keep the access they need",
		},
	}, out)
	assert.Equal(t, "Tailscale would accept this policy. It adds 1 rule, removes 1 rule and changes the tests. "+
		"Names that change: group:family: added eve@example.com, removed ben@example.com; host printer: added 192.0.2.8, removed 192.0.2.7; owners of tag:server: added autogroup:member, removed autogroup:admin. "+
		"What changes in these isn't shown: other settings of the rule: autogroup:member can reach tag:server on tcp:8096 and use example.com/cap/media; the section postures; a section this plugin doesn't know. This was only a check", summary)
	for _, c := range f.calls {
		assert.False(t, strings.HasPrefix(c, "POST") && strings.HasSuffix(c, "/acl"), "the policy was written: %s", c)
	}
}

func TestCheckPolicyNamesEveryChange(t *testing.T) {
	const grants = `"grants": [{"src": ["a@example.com"], "dst": ["b@example.com"], "ip": ["*"]}]`
	for name, tc := range map[string]struct{ now, next, says string }{
		"an empty section acls goes":              {`{"acls": []}`, `{}`, "lets everyone reach everything"},
		"it goes beside grants":                   {`{"acls": [], ` + grants + `}`, `{` + grants + `}`, "the section acls"},
		"it becomes null beside grants":           {`{"acls": [], ` + grants + `}`, `{"acls": null, ` + grants + `}`, "the section acls"},
		"tests change their order":                {`{"acls": [], "tests": [{"src": "a", "accept": ["b:1"]}, {"src": "c", "accept": ["d:1"]}]}`, `{"acls": [], "tests": [{"src": "c", "accept": ["d:1"]}, {"src": "a", "accept": ["b:1"]}]}`, "the section tests"},
		"a rule is of a kind nobody described":    {`{"acls": []}`, `{"acls": [{"action": "accept", "src": ["*"], "dst": ["*:*"], "new": 1}]}`, "adds 1 rule"},
		"only a number's last digit is different": {`{"acls": [], "x": 9007199254740992}`, `{"acls": [], "x": 9007199254740993}`, "a section this plugin doesn't know"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.policy = tc.now
			_, summary := read(t, f, toolCheck, obj{"policy": tc.next})
			assert.Contains(t, summary, tc.says)
			assert.NotContains(t, summary, "changes no rule")
		})
	}
}

func TestCheckPolicyRefused(t *testing.T) {
	f := newFake(t)
	for name, tc := range map[string]struct {
		answer any
		want   []any
	}{
		"a test fails": {obj{"message": "test(s) failed", "data": []obj{
			{"user": "ben@example.com", "errors": []string{`address "tag:server:443": want: Accept, got: Drop`, `address "tag:server:22": want: Drop, got: Accept`}},
			{"user": canary, "errors": []string{`[acl test error]: user or host is invalid: unknown user or host: "` + canary + `"`, canary}},
		}}, []any{
			"a test of someone fails for another reason", "a test of someone names something, which Tailscale doesn't know as a user or host",
			"a test says ben@example.com must not reach tag:server:22, and it can", "a test says ben@example.com must reach tag:server:443, and it can't",
		}},
		"a line":     {obj{"message": "line 7, column 3: " + canary}, []any{"Tailscale can't accept the file at line 7, column 3"}},
		"no meaning": {obj{"message": canary}, []any{"Tailscale gives a reason that Marmot doesn't know. Paste the file into the editor on the Access controls page of the admin console to see it, without saving"}},
	} {
		t.Run(name, func(t *testing.T) {
			f.check = func(string, string) any { return tc.answer }
			out, summary := read(t, f, toolCheck, obj{"policy": homePolicy})
			assert.Equal(t, "refused", out["result"])
			assert.Equal(t, tc.want, out["reasons"])
			assert.Contains(t, summary, "would refuse")
		})
	}
	f.check = func(string, string) any { t.Error("a text that is no policy was sent"); return nil }
	for text, want := range map[string]string{
		"{\n\"acls\": [" + canary + "]}": "it is not a valid policy file at line 2, column 10",
		`[{"src": "ada@example.com"}]`:   "it is not a valid policy file: it must be one object in braces",
		`null`:                           "it is not a valid policy file: it must be one object in braces",
		`{"acls": "` + canary + `"}`:     "it is not a valid policy file: the section acls has a value of the wrong kind",
	} {
		out, _ := read(t, f, toolCheck, obj{"policy": text})
		assert.Equal(t, "refused", out["result"])
		assert.Equal(t, []any{want}, out["reasons"])
	}
}

func TestCheckPolicyWithoutTheRight(t *testing.T) {
	f := newFake(t)
	f.scope = scopeDevices
	_, err := execute(t, f, toolCheck, obj{"policy": homePolicy})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	require.ErrorContains(t, err, "lacks the scope policy_file:read")
	f.scope = threeScopes
	f.fail["acl/validate"] = http.StatusInternalServerError
	_, err = execute(t, f, toolCheck, obj{"policy": homePolicy})
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
