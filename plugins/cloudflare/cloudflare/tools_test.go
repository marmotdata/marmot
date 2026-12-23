package cloudflare

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func run(f *fakeCloudflare, tool string, params map[string]any, extra ...obj) (*pluginsdk.ToolResult, error) {
	return (&Source{}).ExecuteTool(f.t.Context(), f.config(extra...), pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:test@example.com", Origin: "task_run:1"})
}

func read[T any](t *testing.T, f *fakeCloudflare, tool string, params map[string]any, extra ...obj) (T, *pluginsdk.ToolResult) {
	t.Helper()
	res, err := run(f, tool, params, extra...)
	require.NoError(t, err)
	assert.NotContains(t, string(res.Output)+res.Summary+strings.Join(res.Warnings, " "), canary)
	assert.NotContains(t, string(res.Output), token)
	assert.True(t, res.Untrusted)
	var out T
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res
}

func TestNameStatus(t *testing.T) {
	f := home(t)
	got, res := read[nameAnswer](t, f, toolName, map[string]any{"name": " https://Photos.example.com/albums?x=1 "})
	assert.Equal(t, "photos.example.com", res.Target)
	assert.Equal(t, nameAnswer{
		Name: "photos.example.com", Who: whoAccess, Why: "The Access application Photos decides who gets in",
		Records:  []recordAnswer{{"photos.example.com", "CNAME", []string{homeID + ".cfargotunnel.com"}, true}},
		Tunnel:   &throughAnswer{Name: "home", State: "healthy", Connections: 4, LeadsTo: []string{"http://immich:2283"}},
		Access:   &accessAnswer{Application: "Photos", Covers: []string{"photos.example.com"}, Policies: []string{"Family: lets in after signing in by email address, requires country"}},
		Problems: []string{},
	}, got)

	got, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "attic.example.com"})
	assert.Equal(t, []string{"The tunnel attic is down"}, got.Problems)
	assert.Contains(t, got.Tunnel.Configured, "can't see where the name leads")

	got, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "stray.example.com"})
	assert.Equal(t, whoUnknown, got.Who)
	assert.Equal(t, []string{"The tunnel home has no route for stray.example.com"}, got.Problems)

	got, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "ghost.example.com"})
	assert.Equal(t, whoUnknown, got.Who)
	assert.Equal(t, []string{"The tunnel home has a route for this name, but no DNS record leads there"}, got.Problems)

	got, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "vpn.example.com"})
	assert.Equal(t, isHome, got.Note)
	got, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "old.example.com"})
	assert.Equal(t, notHome, got.Note)

	_, err := run(f, toolName, map[string]any{"name": "photos.example.net"})
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.ErrorContains(t, err, "It sees example.com")
	_, err = run(f, toolName, map[string]any{"name": "photos"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestExposure(t *testing.T) {
	got, res := read[exposureAnswer](t, home(t), toolExposure, nil)
	var names []string
	for _, n := range got.Names {
		names = append(names, n.Name+": "+n.Who)
	}
	assert.Equal(t, []string{
		"attic.example.com: anyone", "blog.example.com: anyone", "books.example.com: anyone", "old.example.com: anyone", "vpn.example.com: anyone",
		"api.example.com: anyone, for part of it", "stray.example.com: unknown", "www.example.com: unknown", "photos.example.com: only who Access lets in", "nas.example.com: only your own network",
	}, names, "the most open first")
	assert.Equal(t, "6 of 10 names are open to anyone, in full or in part, and Marmot can't tell for 2", res.Summary)
	assert.Equal(t, []string{"hosting.example.net"}, got.Names[1].LeadsTo)
	assert.Contains(t, got.Names[1].Note, "outside the domains Marmot sees")
	assert.Equal(t, []string{"The tunnel home has a route for ghost.example.com, but no DNS record leads there", "The tunnel attic is down"}, got.Problems)
	assert.Equal(t, "the tunnel home", got.Names[2].Through)
	assert.Equal(t, []string{"http://192.0.2.10:8083"}, got.Names[2].LeadsTo)
	assert.Equal(t, isHome, got.Names[4].Note)
	assert.Empty(t, got.NotRead)
	assert.Empty(t, res.Warnings)
}

// A tool goes on without a part the token can't read, says which permission is missing and never calls a name open or safe on a guess.
func TestToolsWithoutAPermission(t *testing.T) {
	f := home(t)
	f.fail[appsPath] = http.StatusForbidden
	got, res := read[exposureAnswer](t, f, toolExposure, nil)
	assert.Contains(t, res.Summary, "and Marmot can't tell for 6")
	assert.Equal(t, []string{"the token can't read the Access applications, which needs the permission Access: Apps and Policies Read"}, got.NotRead)
	assert.Equal(t, 3, got.Counts[whoAnyone], "only what Access has no say in")

	f = home(t)
	f.fail[recordsPath] = http.StatusForbidden
	exposed, res := read[exposureAnswer](t, f, toolExposure, nil)
	assert.Equal(t, 4, len(exposed.Names), "the names the tunnel publishes")
	assert.Contains(t, res.Summary, "can't tell")
	name, _ := read[nameAnswer](t, f, toolName, map[string]any{"name": "vpn.example.com"})
	assert.Equal(t, whoUnknown, name.Who)

	f = home(t)
	f.fail[tunnelsPath] = http.StatusForbidden
	name, _ = read[nameAnswer](t, f, toolName, map[string]any{"name": "books.example.com"})
	assert.Equal(t, whoAnyone, name.Who)
	assert.Nil(t, name.Tunnel)
	unseen, _ := read[exposureAnswer](t, f, toolExposure, nil)
	assert.Equal(t, "books.example.com", unseen.Names[2].Name)
	assert.Equal(t, "a tunnel", unseen.Names[2].Through)

	name, _ = read[nameAnswer](t, home(t), toolName, map[string]any{"name": "books.example.com"}, obj{"leave_out": []string{"access"}})
	assert.Equal(t, []string{"the Access applications are left out in the plugin's settings"}, name.NotRead)
}

// More rights than needed is worth a word and never stops a read or a run.
func TestTooManyRights(t *testing.T) {
	f := home(t)
	f.data["/zones"].([]obj)[0]["permissions"] = []string{"#zone:read", "#dns_records:edit"}
	discoverFake(t, f)
	_, res := read[exposureAnswer](t, f, toolExposure, nil)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "#dns_records:edit")
}

func TestToolErrors(t *testing.T) {
	for code, want := range map[int]codes.Code{401: codes.Unauthenticated, 429: codes.ResourceExhausted} {
		f := home(t)
		f.fail["/zones"] = code
		_, err := run(f, toolExposure, nil)
		assert.Equal(t, want, status.Code(err))
		assert.NotContains(t, err.Error(), canary)
	}
	_, err := (&Source{}).PlanTool(t.Context(), nil, pluginsdk.ToolRequest{Tool: toolName})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestNamesAsPeopleTypeThem(t *testing.T) {
	f := home(t)
	f.record("A", "xn--bcher-kva.example.com", "203.0.113.7", true)
	got, res := read[nameAnswer](t, f, toolName, map[string]any{"name": "https://Bücher.example.com/"})
	assert.Equal(t, "xn--bcher-kva.example.com", res.Target)
	assert.Equal(t, whoAnyone, got.Who)
	assert.Contains(t, got.Note, "can go around Cloudflare", "a proxied address still answers for itself")
}

// Records that a mail provider asks for are no services of the home, so they don't raise the count.
func TestNamesForMailAreListedApart(t *testing.T) {
	f := home(t)
	_, before := read[exposureAnswer](t, f, toolExposure, nil)
	f.record("CNAME", "fm1._domainkey.example.com", "fm1.example.net", false)
	f.record("SRV", "_imaps._tcp.example.com", "0 1 993 imap.example.net", false)
	f.record("CNAME", "_open.example.com", homeID+".cfargotunnel.com", true)
	f.record("A", "_nas.example.com", "203.0.113.7", false)
	f.record("AAAA", "go.example.com", "100::", true)
	got, res := read[exposureAnswer](t, f, toolExposure, nil)
	assert.Equal(t, []string{"_imaps._tcp.example.com", "fm1._domainkey.example.com"}, got.Technical)
	assert.Equal(t, "6 of 10 names are open to anyone, in full or in part, and Marmot can't tell for 2", before.Summary)
	assert.Equal(t, "8 of 13 names are open to anyone, in full or in part, and Marmot can't tell for 3", res.Summary, "one that goes through a tunnel or to an address counts")
	for _, n := range got.Names {
		if n.Name == "go.example.com" {
			assert.Empty(t, n.Note, "nothing is at a placeholder address")
		}
	}
}
