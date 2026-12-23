package unraid

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discoverFake(t *testing.T, f *fakeUnraid, extra ...obj) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	require.NoError(t, err)
	clean(t, res)
	return res
}

// clean fails when a planted secret or the key is in an answer.
func clean(t *testing.T, answer any) {
	t.Helper()
	text, err := json.Marshal(answer)
	require.NoError(t, err)
	assert.NotContains(t, string(text), canary)
	assert.NotContains(t, string(text), key)
}

func fails(t *testing.T, f *fakeUnraid, extra ...obj) string {
	t.Helper()
	_, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canary)
	assert.NotContains(t, err.Error(), key)
	return err.Error()
}

func byName(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out, mrns := map[string]pluginsdk.Asset{}, map[string]bool{}
	for _, a := range res.Assets {
		key := a.Type + " " + *a.Name
		assert.NotContains(t, out, key)
		assert.False(t, mrns[*a.MRN], "an MRN sent twice: %s", *a.MRN)
		mrns[*a.MRN] = true
		out[key] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	names := map[string]string{}
	for _, a := range res.Assets {
		names[*a.MRN] = a.Type + " " + *a.Name
	}
	var out []string
	for _, e := range res.Lineage {
		from, to := names[e.Source], names[e.Target]
		if to == "" {
			to = "elsewhere " + e.Target
		}
		out = append(out, from+" "+e.Type+" "+to)
	}
	slices.Sort(out)
	return out
}

func statistics(res *pluginsdk.DiscoveryResult, mrn string) map[string]float64 {
	out := map[string]float64{}
	for _, s := range res.Statistics {
		if s.AssetMRN == mrn {
			out[s.MetricName] = s.Value
		}
	}
	return out
}

func TestDiscoverHome(t *testing.T) {
	res := discoverFake(t, home(t))
	assets := byName(t, res)
	var names []string
	for name := range assets {
		names = append(names, name)
	}
	assert.ElementsMatch(t, []string{
		"Server Tower", "Disk parity", "Disk disk1", "Disk disk2", "Disk cache", "Disk cache2", "Disk flash", "Share media", "Share appdata", "Share isos",
		"Container plex", "Container backup", "Container old-wiki", "Virtual Machine Home Assistant", "Virtual Machine Windows 11",
	}, names)

	assert.Equal(t, map[string]any{"hostname": "Tower", "unraid_version": "7.2.9", "api_version": "4.37.7", "array_state": "started"}, assets["Server Tower"].Metadata)
	assert.Equal(t, map[string]any{"role": "pool", "pool": "cache", "status": "in use", "disk_type": "SSD", "size_bytes": 1000204886016.0}, assets["Disk cache2"].Metadata)
	assert.Equal(t, map[string]any{"role": "boot", "status": "in use", "file_system": "vfat", "size_bytes": 16006512640.0}, assets["Disk flash"].Metadata)
	assert.Equal(t, map[string]any{"host": "Tower", "image": "example/plex:latest", "state": "running", "health": "healthy", "unraid_autostart": true, "unraid_update_available": true}, assets["Container plex"].Metadata)
	assert.NotContains(t, assets["Container old-wiki"].Metadata, "unraid_update_available")
	assert.Equal(t, "shut off", assets["Virtual Machine Windows 11"].Metadata["state"])

	assert.Equal(t, "mrn://asset/server/unraid/tower", *assets["Server Tower"].MRN)
	assert.Equal(t, "mrn://asset/disk/unraid/tower.disk1", *assets["Disk disk1"].MRN)
	// These are the names the Docker plugin gives them: AssetMRN("Container", "Docker", host, name).
	assert.Equal(t, "mrn://asset/container/docker/tower.plex", *assets["Container plex"].MRN)
	assert.Equal(t, []string{"Docker"}, assets["Container plex"].Providers)

	assert.Equal(t, map[string]float64{"temperature_celsius": 31, "errors": 0, "used_bytes": 1999416736000, "free_bytes": 1999416735000}, statistics(res, *assets["Disk disk1"].MRN))
	assert.Equal(t, map[string]float64{"errors": 0, "used_bytes": 3918856802000, "free_bytes": 79976669000}, statistics(res, *assets["Disk disk2"].MRN))
	assert.Equal(t, map[string]float64{"free_bytes": 2079393404000}, statistics(res, *assets["Share media"].MRN))

	assert.Equal(t, []string{
		"Server Tower CONTAINS Container backup", "Server Tower CONTAINS Container old-wiki", "Server Tower CONTAINS Container plex",
		"Server Tower CONTAINS Disk cache", "Server Tower CONTAINS Disk cache2", "Server Tower CONTAINS Disk disk1", "Server Tower CONTAINS Disk disk2", "Server Tower CONTAINS Disk flash", "Server Tower CONTAINS Disk parity",
		"Server Tower CONTAINS Share appdata", "Server Tower CONTAINS Share isos", "Server Tower CONTAINS Share media",
		"Server Tower CONTAINS Virtual Machine Home Assistant", "Server Tower CONTAINS Virtual Machine Windows 11",
		"Server Tower CONTAINS elsewhere mrn://asset/host/docker/tower",
		"Share appdata DEPENDS_ON Container backup", "Share appdata DEPENDS_ON Container plex", "Share media DEPENDS_ON Container plex",
	}, edges(res))
}

func TestDiscoverTwiceIsTheSame(t *testing.T) {
	f := home(t)
	assert.Equal(t, discoverFake(t, f), discoverFake(t, f))
}

func TestZones(t *testing.T) {
	f := home(t)
	for name, tc := range map[string]struct {
		config    obj
		container string
	}{
		"the same":          {obj{"zone": "attic"}, "mrn://asset/container/docker@attic/tower.plex"},
		"another":           {obj{"zone": "attic", "docker_zone": "cellar"}, "mrn://asset/container/docker@cellar/tower.plex"},
		"none for Docker":   {obj{"zone": "attic", "docker_zone": "-"}, "mrn://asset/container/docker/tower.plex"},
		"only one for them": {obj{"docker_zone": "cellar"}, "mrn://asset/container/docker@cellar/tower.plex"},
	} {
		t.Run(name, func(t *testing.T) {
			res := discoverFake(t, f, tc.config)
			assets := byName(t, res)
			assert.Equal(t, tc.container, *assets["Container plex"].MRN)
			want := "mrn://asset/server/unraid/tower"
			if z, ok := tc.config["zone"]; ok {
				want = "mrn://asset/server/unraid@" + z.(string) + "/tower"
			}
			assert.Equal(t, want, *assets["Server Tower"].MRN)
			assert.Contains(t, edges(res), "Server Tower CONTAINS elsewhere "+strings.Replace(strings.Replace(tc.container, "/container/", "/host/", 1), ".plex", "", 1))
		})
	}
}

// Docker tells Web from web and MRNs don't. The second name carries the digest the Docker plugin gives it.
func TestNamesThatDifferInCase(t *testing.T) {
	f := home(t)
	f.data["docker"].(obj)["containers"] = []obj{containerOf("Web", "RUNNING", "Up 1 hour"), containerOf("web", "RUNNING", "Up 1 hour")}
	for range 2 {
		assets := byName(t, discoverFake(t, f))
		assert.Equal(t, "mrn://asset/container/docker/tower.web", *assets["Container Web"].MRN)
		assert.Equal(t, "mrn://asset/container/docker/tower.web~4b5e57f6", *assets["Container web"].MRN)
		slices.Reverse(f.containers())
	}
}

func TestLinkedContainerKeepsItsOwnName(t *testing.T) {
	f := home(t)
	f.containers()[0]["names"] = []string{"/wiki/db", "/plex"}
	assert.Contains(t, byName(t, discoverFake(t, f)), "Container plex")
}

func TestContainerStates(t *testing.T) {
	for text, want := range map[string][2]string{
		"Up 3 days": {"running", ""}, "Up 3 days (healthy)": {"running", "healthy"}, "Up 2 hours (unhealthy)": {"running", "unhealthy"}, "Up 1 second (health: starting)": {"running", "starting"},
		"Up 3 days (Paused)": {"paused", ""}, "Exited (137) 2 days ago": {"exited", ""}, "Created": {"created", ""}, "Restarting (1) 4 seconds ago": {"restarting", ""}, "Dead": {"dead", ""}, "": {"exited", ""},
	} {
		state, health := (&container{State: "EXITED", Status: text}).state()
		assert.Equal(t, want, [2]string{state, health}, text)
	}
}

// A part Unraid gives no answer for is named with what to do, and nothing of it is sent, so that Marmot keeps what it knew.
func TestPartsNotRead(t *testing.T) {
	stopped := func(f *fakeUnraid) { f.array()["state"] = "STOPPED" }
	for name, tc := range map[string]struct {
		change func(*fakeUnraid)
		// says holds a piece of the reason for each asset type that wasn't read.
		says map[string]string
	}{
		"no right to shares":     {func(f *fakeUnraid) { f.refuse[partShares] = denies }, map[string]string{"Share": "The key may not read the shares, which needs the right to read SHARE. Give the key that right in Unraid, or add shares to the parts to leave out in the advanced settings."}},
		"no right to containers": {func(f *fakeUnraid) { f.refuse[partContainers] = denies }, map[string]string{"Container": "The key may not read the containers, which needs the right to read DOCKER. Give the key that right"}},
		"no right to two":        {func(f *fakeUnraid) { f.refuse[partVMs], f.refuse[partDisks] = denies, denies }, map[string]string{"Virtual Machine": "read VMS. ", "Disk": "read ARRAY. "}},
		"Docker off": {func(f *fakeUnraid) {
			f.refuse[partContainers] = [2]string{"INTERNAL_SERVER_ERROR", "Docker socket unavailable."}
		}, map[string]string{"Container": "The containers can't be read, because Docker isn't running on the server. If you don't use it, add containers to the parts to leave out in the advanced settings."}},
		"VM Manager off": {func(f *fakeUnraid) {
			f.refuse[partVMs] = [2]string{"INTERNAL_SERVER_ERROR", "Failed to retrieve VM domains: VMs are not available"}
		}, map[string]string{"Virtual Machine": "The virtual machines can't be read, because VM Manager isn't running on the server. If you don't use it, add vms to the parts to leave out in the advanced settings."}},
		"an error":       {func(f *fakeUnraid) { f.refuse[partShares] = [2]string{"INTERNAL_SERVER_ERROR", canary} }, map[string]string{"Share": "The shares can't be read, because Unraid answered with an error. If this stays so, add shares to"}},
		"array stopped":  {stopped, map[string]string{"Share": "The shares can't be read while the array is stopped. Marmot reads them again once the array is started."}},
		"array starting": {func(f *fakeUnraid) { f.vars()["fsState"], f.data["shares"] = "Starting", []obj{} }, map[string]string{"Share": "while the array is starting. Marmot reads them again once"}},
		"maintenance":    {func(f *fakeUnraid) { f.vars()["startMode"] = "Maintenance" }, map[string]string{"Share": "while the array is in maintenance mode."}},
		"stopped and Docker off": {func(f *fakeUnraid) {
			stopped(f)
			f.refuse[partContainers] = [2]string{"INTERNAL_SERVER_ERROR", "Docker socket unavailable."}
		}, map[string]string{"Share": "once the array is started.", "Container": "Docker isn't running"}},
		"no right to the state":  {func(f *fakeUnraid) { f.refuse[partState] = denies }, map[string]string{"Share": "The list of shares isn't certain, because the key may not read the state of the array, which needs the right to read VARS. Give the key that right in Unraid, or add shares to"}},
		"an older API":           {func(f *fakeUnraid) { f.without("autoStart") }, map[string]string{"Container": "needs version 7.2 or later. "}},
		"no list of containers":  {func(f *fakeUnraid) { f.data["docker"].(obj)["containers"] = nil }, map[string]string{"Container": "The containers can't be read"}},
		"no list of VMs":         {func(f *fakeUnraid) { f.data["vms"].(obj)["domains"] = nil }, map[string]string{"Virtual Machine": "The virtual machines can't be read"}},
		"a share without a name": {func(f *fakeUnraid) { f.data["shares"].([]obj)[0]["name"] = nil }, map[string]string{"Share": "The shares can't be read"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := home(t)
			tc.change(f)
			res := discoverFake(t, f)
			assert.Len(t, res.NotRead, len(tc.says))
			for _, part := range res.NotRead {
				assert.Equal(t, "mrn://asset/server/unraid/tower", part.Under)
				require.Contains(t, tc.says, part.Type)
				assert.Contains(t, part.Reason, tc.says[part.Type])
			}
			for _, a := range res.Assets {
				assert.NotContains(t, tc.says, a.Type, *a.MRN)
			}
			// The machine is still there while Docker is off.
			assert.Contains(t, edges(res), "Server Tower CONTAINS elsewhere mrn://asset/host/docker/tower")
		})
	}
}

func TestLeaveOut(t *testing.T) {
	f := home(t)
	f.refuse[partVMs], f.refuse[partContainers] = denies, denies
	res := discoverFake(t, f, obj{"leave_out": []string{" VMs", "containers"}})
	assert.Len(t, res.Assets, 10)
	assert.NotContains(t, strings.Join(edges(res), "\n"), "elsewhere")
	assert.NotContains(t, f.asked, askVMs)

	// The state of the array is read even then, or a stopped one would pass for a server without shares.
	f = home(t)
	assert.Len(t, discoverFake(t, f, obj{"leave_out": []string{"disks"}}).Assets, 9)
	assert.Contains(t, edges(discoverFake(t, f, obj{"leave_out": []string{"disks"}})), "Share appdata DEPENDS_ON Container plex")
	f.data["shares"] = []obj{}
	assert.NotContains(t, byName(t, discoverFake(t, f)), "Share media")
	f.vars()["fsState"] = "Stopping"
	res = discoverFake(t, f, obj{"leave_out": []string{"disks"}})
	require.Len(t, res.NotRead, 1)
	assert.Contains(t, res.NotRead[0].Reason, "while the array is stopping")

	// Without the shares the state is only a detail.
	f.refuse[partState] = denies
	res = discoverFake(t, f, obj{"leave_out": []string{"shares"}})
	assert.Empty(t, res.NotRead)
	assert.NotContains(t, byName(t, res)["Server Tower"].Metadata, "array_state")
}

// Before 7.2.5 Unraid doesn't tell about updates, and everything else is there.
func TestWithoutUpdates(t *testing.T) {
	f := home(t)
	f.without("isUpdateAvailable")
	assets := byName(t, discoverFake(t, f))
	assert.Equal(t, "running", assets["Container plex"].Metadata["state"])
	assert.NotContains(t, assets["Container plex"].Metadata, "unraid_update_available")
}

func TestServerThatDoesNotAnswer(t *testing.T) {
	reply := func(status int, body string, header ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < len(header); i += 2 {
				w.Header().Set(header[i], header[i+1])
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		says   string
	}{
		"a page":           {reply(200, "<html>"+canary), "not Unraid's API"},
		"nothing":          {reply(200, "{}"), "not Unraid's API"},
		"no such page":     {reply(404, canary), "version 7.2"},
		"401":              {reply(401, `{"error":{"message":"`+canary+`"}}`), "doesn't accept the API key"},
		"429":              {reply(429, `{"error":{}}`), "refuses more calls"},
		"API not running":  {reply(502, "<html>"), "Unraid's API behind it doesn't"},
		"sent to https":    {reply(302, "", "Location", "https://tower.local/graphql?x="+canary), "sends its visitors on to https://tower.local."},
		"sent to sign in":  {reply(302, "", "Location", "/login"), "not Unraid's API"},
		"other form":       {reply(200, `{"data":{"info":"`+canary+`"}}`), "in a form the plugin doesn't know"},
		"no name":          {reply(200, `{"data":{"info":{"os":{"hostname":null}}}}`), "doesn't say the server's name"},
		"429 as an error":  {reply(200, `{"data":null,"errors":[{"message":"ThrottlerException: Too Many Requests"}]}`), "refuses more calls"},
		"an unknown error": {reply(200, `{"data":null,"errors":[{"message":"`+canary+`"}]}`), "the server's name can't be read"},
	} {
		t.Run(name, func(t *testing.T) {
			f := home(t)
			f.answer = tc.answer
			assert.Contains(t, fails(t, f), tc.says)
		})
	}
	t.Run("wrong key", func(t *testing.T) {
		_, err := (&Source{}).Discover(t.Context(), home(t).config(obj{"api_key": "wrong"}))
		assert.ErrorIs(t, err, errKey)
	})
	t.Run("no right to the name", func(t *testing.T) {
		f := home(t)
		f.refuse[partServer] = denies
		assert.Contains(t, fails(t, f), "right to read INFO")
	})
	t.Run("gone", func(t *testing.T) {
		f := home(t)
		config := f.config()
		f.Close()
		_, err := (&Source{}).Discover(t.Context(), config)
		assert.ErrorContains(t, err, "can't reach Unraid at http://127.0.0.1")
	})
}

// The key is sent only to a server whose certificate was checked or whose fingerprint a person confirmed.
func TestCertificate(t *testing.T) {
	f := home(t)
	var heard int
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { heard++; f.serve(w, r) }))
	t.Cleanup(s.Close)
	sum := sha256.Sum256(s.Certificate().Raw)
	print := strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
	try := func(fingerprint string) error {
		_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": s.URL, "api_key": key, "certificate_fingerprint": fingerprint})
		return err
	}
	// A host offers to trust the fingerprint in this error.
	var untrusted *pluginsdk.CertificateError
	require.ErrorAs(t, try(""), &untrusted)
	assert.Equal(t, print, untrusted.Fingerprint)
	assert.False(t, untrusted.Changed)
	assert.ErrorContains(t, untrusted, "_unraid_bundle.pem")
	err := try(strings.Repeat("ab", 32))
	require.ErrorAs(t, err, &untrusted)
	assert.True(t, untrusted.Changed)
	assert.ErrorContains(t, err, "not the one you trusted")
	assert.ErrorContains(t, err, print)
	assert.Zero(t, heard)
	require.NoError(t, try("sha256 Fingerprint="+strings.ToLower(print)))
	assert.NotZero(t, heard)
}

func TestConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		config obj
		says   string
	}{
		"no address":          {obj{"host": ""}, "host"},
		"no scheme":           {obj{"host": "tower.local"}, "must start with http"},
		"another scheme":      {obj{"host": "ftp://tower.local"}, "must start with http"},
		"password in address": {obj{"host": "http://root:" + canary + "@tower.local"}, "leave the user and password out"},
		"unreadable":          {obj{"host": "http://root:" + canary + "@tower local"}, "must start with http"},
		"no key":              {obj{"api_key": " "}, "api_key"},
		"not a key":           {obj{"api_key": canary + " " + key}, "doesn't look like"},
		"unknown part":        {obj{"leave_out": []string{"logs"}}, "disks, shares, containers and vms"},
		"short fingerprint":   {obj{"host": "https://tower.local", "certificate_fingerprint": "ab:cd"}, "64 characters"},
		"SHA-1":               {obj{"host": "https://tower.local", "certificate_fingerprint": strings.Repeat("ab", 20)}, "SHA-1"},
		"fingerprint on http": {obj{"certificate_fingerprint": strings.Repeat("ab", 32)}, "no certificate to check"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := pluginsdk.RawConfig(with(obj{"host": "http://tower.local", "api_key": key}, tc.config))
			_, err := (&Source{}).Validate(raw)
			require.ErrorContains(t, err, tc.says)
			assert.NotContains(t, err.Error(), canary)
		})
	}
	for given, want := range map[string]string{
		"http://tower.local": "http://tower.local", "https://tower.local/Dashboard#x": "https://tower.local", "http://192.168.1.5:8080/Main?a=b": "http://192.168.1.5:8080", "http://[fd00::5]/": "http://[fd00::5]",
	} {
		config, err := parseConfig(pluginsdk.RawConfig{"host": " " + given + "\n", "api_key": key})
		require.NoError(t, err)
		assert.Equal(t, want, config.Host)
	}
}

func TestFieldsInView(t *testing.T) {
	var inView []string
	for _, f := range Meta().ConfigSpec {
		if f.Group == "" {
			inView = append(inView, f.Name)
		}
	}
	assert.ElementsMatch(t, []string{"host", "api_key", "certificate_fingerprint"}, inView)
}

func TestBuiltBinary(t *testing.T) {
	bin := plugintest.Build(t, "..")
	meta, err := bin.Meta(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "unraid", meta.ID)
	assert.NotEmpty(t, meta.MarmotVersion)
	assert.True(t, meta.Federates)
	for _, s := range meta.AssetSchemas {
		for _, field := range s.Fields {
			assert.NotEmpty(t, field.Description, s.DisplayName+"."+field.Name)
		}
	}
	res, err := bin.Discover(t.Context(), home(t).config())
	require.NoError(t, err)
	assert.Len(t, res.Assets, 15)

	// A Marmot that can't keep an unread part gets an error, so that it removes nothing.
	f := home(t)
	f.refuse[partVMs] = denies
	_, err = bin.Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "read VMS")
	res, err = bin.Discover(pluginsdk.AcceptNotRead(t.Context()), f.config())
	require.NoError(t, err)
	assert.Len(t, res.NotRead, 1)
}

// The link in the README asks for exactly what the plugin reads. Unraid's page drops a scope whose action isn't one of its own, such as read_any, without saying so.
func TestReadmeLink(t *testing.T) {
	text, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	_, scopes, found := strings.Cut(string(text), "&scopes=")
	require.True(t, found)
	scopes, _, _ = strings.Cut(scopes, ")")
	var want []string
	for _, p := range questions {
		if scope := strings.ToLower(p.right()) + ":read_any"; !slices.Contains(want, scope) {
			want = append(want, scope)
		}
	}
	assert.ElementsMatch(t, want, strings.Split(scopes, ","))
}
