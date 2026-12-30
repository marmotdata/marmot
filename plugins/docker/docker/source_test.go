package docker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type labelCase struct {
	Labels         map[string]string `json:"labels"`
	WatchtowerRuns bool              `json:"watchtower_runs"`
	ManagedBy      []manager         `json:"managed_by"`
}

func loadLabels(t *testing.T, name string) labelCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "labels", name+".json"))
	require.NoError(t, err)
	var out labelCase
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

func TestManagedBy(t *testing.T) {
	for _, name := range []string{"bare", "compose", "portainer", "watchtower", "watchtower-labelled-out", "unraid", "truenas"} {
		c := loadLabels(t, name)
		assert.Equal(t, c.ManagedBy, managedBy(c.Labels, c.WatchtowerRuns), name)
	}
	both := managedBy(loadLabels(t, "compose").Labels, true)
	require.Len(t, both, 2)
	assert.Equal(t, "watchtower", both[1].Manager)
}

func TestWatchtowerRuns(t *testing.T) {
	for image, want := range map[string]bool{
		"containrrr/watchtower": true, "ghcr.io/nicholas-fedor/watchtower:1.12": true, "registry.example.com:5000/watchtower@sha256:ab": true,
		"example/watchtower-ui": false, "nginx": false,
	} {
		assert.Equal(t, want, watchtowerRuns([]containerItem{{Image: image, State: "running"}}), image)
		assert.False(t, watchtowerRuns([]containerItem{{Image: image, State: "exited"}}), image)
	}
	assert.True(t, watchtowerRuns([]containerItem{{Image: "sha256:ab", State: "running", Labels: map[string]string{labelWatchtower: "true"}}}))
}

// home is a small home server: a compose project whose containers need each other, a container in another's network, a stopped one and a one-off run.
func home(t *testing.T) *fakeDocker {
	f := newFake(t)
	web := loadLabels(t, "compose").Labels
	db := map[string]string{labelProject: "media", labelService: "db"}
	f.containers = []obj{
		container("c1", "media-jellyfin-1", "jellyfin/jellyfin:10", web, func(c obj) {
			c["Config"].(obj)["Env"] = []string{"JELLYFIN_KEY=x", "PATH=/bin", "FLAG"}
			c["State"].(obj)["Health"] = obj{"Status": "healthy"}
			c["NetworkSettings"] = obj{"Networks": obj{"media": obj{"IPAddress": "172.20.0.4"}}, "Ports": obj{
				"8096/tcp": []obj{{"HostIp": "0.0.0.0", "HostPort": "8096"}, {"HostIp": "::", "HostPort": "8096"}},
				"9000/udp": []obj{{"HostIp": "192.0.2.4", "HostPort": "9000"}},
				"7000/tcp": nil,
			}}
			c["Mounts"] = []obj{
				{"Type": "volume", "Name": "media_config", "Source": "/var/lib/docker/volumes/media_config/_data", "Destination": "/config", "RW": true},
				{"Type": "bind", "Source": "/srv/films", "Destination": "/films", "RW": false},
			}
		}),
		container("c2", "media-db-1", "postgres", db, func(c obj) {
			c["NetworkSettings"] = obj{"Networks": obj{"media": obj{}}}
			c["RestartCount"] = 7
		}),
		container("c3", "vpn", "vpn:1", nil, nil),
		container("c4", "torrent", "torrent:1", nil, func(c obj) {
			c["HostConfig"] = obj{"NetworkMode": "container:c3", "RestartPolicy": obj{"Name": "on-failure", "MaximumRetryCount": 3}, "Privileged": true, "PortBindings": obj{"80/tcp": []obj{{"HostIp": "", "HostPort": "8080"}}, "81/tcp": []obj{{"HostPort": ""}}}}
			c["State"].(obj)["Status"] = "exited"
			c["NetworkSettings"] = obj{"Networks": obj{}}
		}),
		container("c5", "media-db-run-1", "postgres", map[string]string{labelProject: "media", labelService: "db", labelOneOff: "True"}, nil),
	}
	f.images = []obj{
		{"Id": "sha256:jellyfin/jellyfin", "RepoTags": []string{"aaa:1", "jellyfin/jellyfin:10"}, "Created": 1700000000, "Size": 100, "Labels": obj{labelImageSource: "https://github.com/jellyfin/jellyfin"}},
		{"Id": "sha256:postgres", "RepoTags": []string{"postgres:latest"}, "RepoDigests": []string{"postgres@sha256:12"}},
		{"Id": "sha256:vpn", "RepoTags": nil, "RepoDigests": []string{"vpn@sha256:34"}},
		{"Id": "sha256:torrent", "RepoTags": []string{"<none>:<none>"}, "RepoDigests": []string{"<none>@<none>"}},
		{"Id": "sha256:unused", "RepoTags": []string{"unused:1"}},
	}
	f.networks = []obj{
		{"Name": "none", "Driver": "null"}, {"Name": "bridge", "Driver": "bridge", "Scope": "local"},
		{"Name": "media", "Driver": "bridge", "Scope": "local", "Internal": true, "IPAM": obj{"Config": []obj{{"Subnet": "172.20.0.0/16"}}}},
	}
	f.volumes = []obj{{"Name": "media_config", "Driver": "local", "Mountpoint": "/var/lib/docker/volumes/media_config/_data"}}
	return f
}

func discoverFake(t *testing.T, f *fakeDocker, extra ...obj) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	require.NoError(t, err)
	return res
}

func TestDiscover(t *testing.T) {
	f := home(t)
	res := discoverFake(t, f, obj{"tags": []string{"home", "${state}"}})

	got := map[string]map[string]any{}
	for _, a := range res.Assets {
		assert.NotContains(t, got, *a.MRN, "an MRN sent twice")
		assert.Equal(t, []string{"Docker"}, a.Providers)
		got[*a.MRN] = a.Metadata
	}
	assert.Equal(t, map[string]map[string]any{
		"mrn://asset/host/docker/tower":                  {"engine_version": "29.4.0", "api_version": "1.54", "os": "Debian GNU/Linux 13", "architecture": "x86_64", "storage_driver": "overlay2", "rootless": false},
		"mrn://asset/compose-project/docker/tower.media": {"host": "tower", "working_directory": "/srv/stacks/media", "config_files": []any{"/srv/stacks/media/compose.yaml", "/srv/stacks/media/compose.override.yaml"}, "services": []any{"db", "jellyfin"}},
	}, pick(got, "mrn://asset/host/docker/tower", "mrn://asset/compose-project/docker/tower.media"), "%v", keys(got))
	assert.Len(t, res.Assets, 1+1+4+4+2+1)

	byName := func(assetType, name string) pluginsdk.Asset {
		i := slices.IndexFunc(res.Assets, func(a pluginsdk.Asset) bool { return a.Type == assetType && *a.Name == name })
		require.GreaterOrEqual(t, i, 0, "%s %s", assetType, name)
		return res.Assets[i]
	}
	jellyfin := byName(typeContainer, "media-jellyfin-1")
	assert.Equal(t, []string{"home", "running"}, jellyfin.Tags)
	m := jellyfin.Metadata
	assert.Equal(t, []any{"FLAG", "JELLYFIN_KEY", "PATH"}, m["environment_names"])
	assert.Equal(t, []any{"192.0.2.4:9000:9000/udp", "8096:8096/tcp"}, m["ports"])
	assert.Equal(t, []any{"172.20.0.4"}, m["addresses"])
	assert.Equal(t, []any{"/srv/films:/films:ro", "media_config:/config"}, m["mounts"])
	assert.Equal(t, "healthy", m["health"])
	assert.Equal(t, "unless-stopped", m["restart_policy"])

	torrent := byName(typeContainer, "torrent").Metadata
	assert.Equal(t, "vpn", torrent["network_of"])
	assert.Equal(t, []any{"8080:80/tcp", "random:81/tcp"}, torrent["ports"])
	assert.Equal(t, "on-failure:3", torrent["restart_policy"])
	assert.Equal(t, "exited", torrent["state"])
	assert.Equal(t, noHealthCheck, torrent["health"])
	assert.Equal(t, true, torrent["privileged"])
	assert.NotContains(t, torrent, "managed_by")

	assert.Equal(t, "https://github.com/jellyfin/jellyfin", byName(typeImage, "jellyfin/jellyfin:10").Metadata["source_repository"])
	byName(typeImage, "postgres:latest")
	byName(typeImage, "vpn@sha256:34")
	byName(typeImage, "sha256:torrent")
	assert.Equal(t, []any{"172.20.0.0/16"}, byName(typeNetwork, "media").Metadata["subnets"])

	d := discovery{config: &Config{}, host: "tower"}
	host, project := d.mrn(typeHost, ""), d.mrn(typeProject, "media")
	c := func(name string) string { return d.mrn(typeContainer, name) }
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: host, Target: project, Type: "CONTAINS"},
		{Source: host, Target: c("vpn"), Type: "CONTAINS"},
		{Source: host, Target: c("torrent"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeImage, "jellyfin/jellyfin:10"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeImage, "postgres:latest"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeImage, "vpn@sha256:34"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeImage, "sha256:torrent"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeNetwork, "bridge"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeNetwork, "media"), Type: "CONTAINS"},
		{Source: host, Target: d.mrn(typeVolume, "media_config"), Type: "CONTAINS"},
		{Source: project, Target: c("media-jellyfin-1"), Type: "CONTAINS"},
		{Source: project, Target: c("media-db-1"), Type: "CONTAINS"},
		{Source: d.mrn(typeImage, "jellyfin/jellyfin:10"), Target: c("media-jellyfin-1"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeImage, "postgres:latest"), Target: c("media-db-1"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeImage, "vpn@sha256:34"), Target: c("vpn"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeImage, "sha256:torrent"), Target: c("torrent"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeNetwork, "media"), Target: c("media-jellyfin-1"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeNetwork, "media"), Target: c("media-db-1"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeNetwork, "bridge"), Target: c("vpn"), Type: "DEPENDS_ON"},
		{Source: d.mrn(typeVolume, "media_config"), Target: c("media-jellyfin-1"), Type: "DEPENDS_ON"},
		{Source: c("media-db-1"), Target: c("media-jellyfin-1"), Type: "DEPENDS_ON"},
		{Source: c("vpn"), Target: c("torrent"), Type: "DEPENDS_ON"},
	}, res.Lineage)
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: c("media-db-1"), MetricName: "restart_count", Value: 7})

	assert.Equal(t, res, discoverFake(t, f, obj{"tags": []string{"home", "${state}"}}), "a second run differs")
}

func pick(m map[string]map[string]any, names ...string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, n := range names {
		if v, ok := m[n]; ok {
			out[n] = v
		}
	}
	return out
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestHostNameZoneAndRootless(t *testing.T) {
	f := newFake(t)
	f.info["SecurityOptions"] = []string{"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}
	res := discoverFake(t, f, obj{"host_name": "nas", "zone": "attic"})
	require.Len(t, res.Assets, 1)
	assert.Equal(t, "mrn://asset/host/docker@attic/nas", *res.Assets[0].MRN)
	assert.Equal(t, true, res.Assets[0].Metadata["rootless"])

	f.info["Name"] = ""
	_, err := (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorIs(t, err, errNoHostName)
}

// A read that fails fails the run (R-PLUGIN-8), but a container removed between the list and its inspect is not a failure.
func TestAFailedReadFailsTheRun(t *testing.T) {
	for _, path := range []string{"/info", "/containers/json", "/containers/c2/json", "/images/json", "/networks", "/volumes"} {
		f := home(t)
		f.fail[path] = refusal{500, "boom"}
		_, err := (&Source{}).Discover(t.Context(), f.config())
		assert.ErrorContains(t, err, "answered 500", path)
	}
	f := home(t)
	f.fail["/containers/c2/json"] = refusal{404, "gone"}
	assert.Len(t, discoverFake(t, f).Assets, 13-2, "the container and its image")
}

func TestBuiltBinary(t *testing.T) {
	bin := plugintest.Build(t, "..")
	meta, err := bin.Meta(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "docker", meta.ID)
	assert.NotEmpty(t, meta.MarmotVersion)
	for _, s := range meta.AssetSchemas {
		assert.NotEmpty(t, s.Fields, s.DisplayName)
		for _, field := range s.Fields {
			assert.NotEmpty(t, field.Description, s.DisplayName+"."+field.Name)
		}
	}
	res, err := bin.Discover(t.Context(), home(t).config())
	require.NoError(t, err)
	assert.Len(t, res.Assets, 13)
}

// Docker tells Web from web, and MRNs do not.
func TestNamesThatDifferOnlyInCase(t *testing.T) {
	f := newFake(t)
	f.containers = []obj{container("c1", "web", "a:1", nil, nil), container("c2", "Web", "a:1", nil, nil)}
	f.images = []obj{{"Id": "sha256:a", "RepoTags": []string{"a:1"}}}
	res := discoverFake(t, f)
	mrns := map[string]bool{}
	for _, a := range res.Assets {
		mrns[*a.MRN] = true
	}
	assert.Len(t, mrns, 4)
	assert.Len(t, res.Lineage, 1+2+2)
	assert.Equal(t, res, discoverFake(t, f))
}
