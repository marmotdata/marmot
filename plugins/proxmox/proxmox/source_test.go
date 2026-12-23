package proxmox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discoverFake(t *testing.T, f *fakeProxmox, extra ...obj) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	require.NoError(t, err)
	return res
}

func byMRN(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		assert.NotContains(t, out, *a.MRN, "an MRN sent twice")
		assert.Equal(t, []string{"Proxmox"}, a.Providers)
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, strings.ReplaceAll(fmt.Sprintf("%s %s %s", e.Source, e.Type, e.Target), "mrn://asset/", ""))
	}
	slices.Sort(out)
	return out
}

func TestCluster(t *testing.T) {
	f := home(t)
	res := discoverFake(t, f, obj{"tags": []string{"home", "${state}"}})
	got := byMRN(t, res)
	names := map[string]string{}
	for mrn, a := range got {
		names[strings.TrimPrefix(mrn, "mrn://asset/")] = *a.Name
	}
	assert.Equal(t, map[string]string{
		"node/proxmox/pve1": "pve1", "node/proxmox/pve2": "pve2",
		"storage/proxmox/home.nas": "nas", "storage/proxmox/home.pve1.local-zfs": "local-zfs (pve1)", "storage/proxmox/home.pve2.local-zfs": "local-zfs (pve2)",
		"virtual-machine/proxmox/home.101": "docker", "lxc-container/proxmox/home.102": "dns.home.example",
		"virtual-machine/proxmox/home.103": "web", "lxc-container/proxmox/home.104": "web",
		"virtual-machine/proxmox/home.105": "test", "virtual-machine/proxmox/home.9000": "debian",
	}, names)

	assert.Equal(t, map[string]any{"cluster": "home", "version": "9.3.1", "cpu_model": "Intel(R) N100", "cpus": 4.0, "memory_bytes": 16e9, "hostname": "pve1"}, got["mrn://asset/node/proxmox/pve1"].Metadata)
	docker := got["mrn://asset/virtual-machine/proxmox/home.101"]
	assert.Equal(t, map[string]any{
		"vmid": 101.0, "node": "pve1", "state": "running", "start_at_boot": true, "template": false, "os_type": "l26", "cpus": 4.0, "memory_mib": 4096.0,
		"disks":    []any{"scsi0: local-zfs:vm-101-disk-0, 32G", "scsi2: /dev/disk/by-id/ata-WDC=1, 4T", "scsi10: local-zfs:vm-101-disk-2, 1T"},
		"hostname": "media", "addresses": []any{"192.0.2.21"}, "guest_agent": true, "proxmox_tags": []any{"docker", "media"}, "pool": "media",
		"protected": false, "high_availability": true, "in_backup_job": true,
	}, docker.Metadata)
	assert.Equal(t, []string{"home", "running"}, docker.Tags)
	assert.Equal(t, map[string]any{
		"vmid": 102.0, "node": "pve1", "state": "running", "start_at_boot": false, "template": false, "os_type": "debian", "memory_mib": 512.0,
		"disks":    []any{"mp0: /tank/media at /media", "rootfs: local-zfs:subvol-102-disk-0, 8G"},
		"hostname": "dns", "addresses": []any{"192.0.2.22"}, "unprivileged": true, "protected": false, "high_availability": false, "in_backup_job": true,
	}, got["mrn://asset/lxc-container/proxmox/home.102"].Metadata)
	assert.Equal(t, map[string]any{
		"vmid": 103.0, "node": "pve2", "state": "running", "start_at_boot": false, "template": false, "cpus": 1.0,
		"disks": []any{"scsi0: local-zfs:vm-103-disk-0, 10G"}, "guest_agent": false, "protected": false, "high_availability": false, "in_backup_job": false,
	}, got["mrn://asset/virtual-machine/proxmox/home.103"].Metadata)
	template := got["mrn://asset/virtual-machine/proxmox/home.9000"].Metadata
	assert.Equal(t, true, template["template"])
	assert.NotContains(t, template, "in_backup_job")
	assert.Equal(t, []any{9000.0}, got["mrn://asset/virtual-machine/proxmox/home.105"].Metadata["cloned_from"])
	assert.Equal(t, map[string]any{"storage_type": "nfs", "content": []any{"backup", "iso"}, "shared": true, "nodes": []any{"pve1", "pve2"}, "server": "192.0.2.5", "remote_path": "/mnt/tank/pve"}, got["mrn://asset/storage/proxmox/home.nas"].Metadata)
	assert.Equal(t, map[string]any{"storage_type": "zfspool", "content": []any{"images", "rootdir"}, "shared": false, "nodes": []any{"pve2"}, "path": "rpool/data"}, got["mrn://asset/storage/proxmox/home.pve2.local-zfs"].Metadata)

	assert.Equal(t, []string{
		"lxc-container/proxmox/home.102 CONTAINS host/docker/dns",
		"lxc-container/proxmox/home.104 CONTAINS host/docker/web",
		"node/proxmox/pve1 CONTAINS lxc-container/proxmox/home.102",
		"node/proxmox/pve1 CONTAINS storage/proxmox/home.nas",
		"node/proxmox/pve1 CONTAINS storage/proxmox/home.pve1.local-zfs",
		"node/proxmox/pve1 CONTAINS virtual-machine/proxmox/home.101",
		"node/proxmox/pve2 CONTAINS lxc-container/proxmox/home.104",
		"node/proxmox/pve2 CONTAINS storage/proxmox/home.nas",
		"node/proxmox/pve2 CONTAINS storage/proxmox/home.pve2.local-zfs",
		"node/proxmox/pve2 CONTAINS virtual-machine/proxmox/home.103",
		"node/proxmox/pve2 CONTAINS virtual-machine/proxmox/home.105",
		"node/proxmox/pve2 CONTAINS virtual-machine/proxmox/home.9000",
		"storage/proxmox/home.pve1.local-zfs DEPENDS_ON lxc-container/proxmox/home.102",
		"storage/proxmox/home.pve1.local-zfs DEPENDS_ON virtual-machine/proxmox/home.101",
		"storage/proxmox/home.pve2.local-zfs DEPENDS_ON lxc-container/proxmox/home.104",
		"storage/proxmox/home.pve2.local-zfs DEPENDS_ON virtual-machine/proxmox/home.103",
		"storage/proxmox/home.pve2.local-zfs DEPENDS_ON virtual-machine/proxmox/home.105",
		"storage/proxmox/home.pve2.local-zfs DEPENDS_ON virtual-machine/proxmox/home.9000",
		"virtual-machine/proxmox/home.101 CONTAINS host/docker/media.home.example",
		"virtual-machine/proxmox/home.9000 DEPENDS_ON virtual-machine/proxmox/home.105",
	}, edges(res))
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: *docker.MRN, MetricName: "snapshots", Value: 1})
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: "mrn://asset/storage/proxmox/home.nas", MetricName: "used_bytes", Value: 900})

	assert.Equal(t, res, discoverFake(t, f, obj{"tags": []string{"home", "${state}"}}), "a second run differs")
}

func TestSingleNode(t *testing.T) {
	f := newFake(t)
	f.data["/cluster/resources"] = []obj{{"type": "node", "node": "pve"}, {"type": "storage", "node": "pve", "storage": "local-lvm", "plugintype": "lvmthin", "content": "images"}}
	f.guest(kindVM, "pve", "100", "haos", "running", obj{"scsi0": "local-lvm:vm-100-disk-0,size=32G"}, nil)
	res := discoverFake(t, f)
	got := byMRN(t, res)
	assert.Len(t, got, 3)
	assert.NotContains(t, got["mrn://asset/node/proxmox/pve"].Metadata, "cluster")
	assert.Contains(t, got, "mrn://asset/virtual-machine/proxmox/pve.100")
	assert.Contains(t, got, "mrn://asset/storage/proxmox/pve.pve.local-lvm")
	for _, s := range res.Statistics {
		assert.Equal(t, "snapshots", s.MetricName, "a storage without a size has no size")
	}

	named := byMRN(t, discoverFake(t, f, obj{"name": "attic", "zone": "shed"}))
	assert.Contains(t, named, "mrn://asset/node/proxmox@shed/attic")
	assert.Contains(t, named, "mrn://asset/virtual-machine/proxmox@shed/attic.100")
	assert.Len(t, discoverFake(t, f, obj{"name": "attic"}).Lineage, 3)
}

// A node that is off would come without its guests' settings, so it is named as not read and the catalog keeps it (R-PLUGIN-8).
func TestNodeOff(t *testing.T) {
	f := home(t)
	f.data["/cluster/status"].([]obj)[1]["online"] = 0
	res := discoverFake(t, f)
	var unread []string
	for _, p := range res.NotRead {
		assert.Equal(t, "The node pve2 is off or out of reach.", p.Reason, "Marmot shows one line for all")
		unread = append(unread, p.Under)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/node/proxmox/pve2", "mrn://asset/storage/proxmox/home.pve2.local-zfs",
		"mrn://asset/virtual-machine/proxmox/home.103", "mrn://asset/lxc-container/proxmox/home.104", "mrn://asset/virtual-machine/proxmox/home.105", "mrn://asset/virtual-machine/proxmox/home.9000",
	}, unread, "all that Proxmox lists there, since a guest may have moved there since the last run")
	got := byMRN(t, res)
	assert.Len(t, got, 1+2+2, "nothing of the node is sent, not even itself")
	assert.Equal(t, []any{"pve1", "pve2"}, got["mrn://asset/storage/proxmox/home.nas"].Metadata["nodes"], "it shares the storage also while it is off")
	for _, e := range res.Lineage {
		assert.NotContains(t, e.Source+e.Target, "pve2")
	}

	f.data["/cluster/status"].([]obj)[2]["online"] = 0
	_, err := (&Source{}).Discover(t.Context(), f.config())
	require.ErrorContains(t, err, "every node that is to be read is off: pve1, pve2")
	f.data["/cluster/status"].([]obj)[2]["online"] = 1

	res = discoverFake(t, f, obj{"skip_nodes": []string{" PVE2 "}})
	got = byMRN(t, res)
	assert.Empty(t, res.NotRead, "a node that is left out is not missed")
	assert.Len(t, got, 1+2+2, "it takes its guests and own storages with it")
	assert.Equal(t, []any{"pve1"}, got["mrn://asset/storage/proxmox/home.nas"].Metadata["nodes"])

	_, err = (&Source{}).Discover(t.Context(), f.config(obj{"skip_nodes": []string{"pve1", "pve2"}}))
	assert.ErrorContains(t, err, "no node left")
}

// High availability starts a guest elsewhere when its node goes, and then it is read there.
func TestGuestMovedFromANodeThatIsOff(t *testing.T) {
	f := home(t)
	f.data["/cluster/status"].([]obj)[1]["online"] = 0
	for _, r := range f.data["/cluster/resources"].([]obj) {
		if r["id"] == "qemu/103" {
			r["node"] = "pve1"
		}
	}
	for path, answer := range f.data {
		if rest, ok := strings.CutPrefix(path, "/nodes/pve2/qemu/103/"); ok {
			f.data["/nodes/pve1/qemu/103/"+rest] = answer
		}
	}
	res := discoverFake(t, f)
	guest := "mrn://asset/virtual-machine/proxmox/home.103"
	assert.Equal(t, "pve1", byMRN(t, res)[guest].Metadata["node"])
	assert.Contains(t, res.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/node/proxmox/pve1", Target: guest, Type: edgeContains})
	assert.False(t, slices.ContainsFunc(res.NotRead, func(p pluginsdk.NotRead) bool { return p.Under == guest }), "it was read")
}

// Whatever is off or unknown and wherever the guests are, what exists is either sent or named as not read, under the name it has when all is up.
func TestNothingThatExistsIsLeftUnsaid(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a test that repeats
	nodes := []string{"pve1", "pve2", "pve3"}
	for round := range 150 {
		f := home(t)
		f.node("pve3")
		f.data["/cluster/status"] = append(f.data["/cluster/status"].([]obj), obj{"type": "node", "id": "node/pve3", "name": "pve3", "online": 1})
		list := f.data["/cluster/resources"].([]obj)
		for _, name := range []string{"Media", "media", "NAS"} {
			f.data["/storage"] = append(f.data["/storage"].([]obj), obj{"storage": name, "server": "192.0.2.6", "export": "/" + name})
			for _, node := range nodes {
				if random.IntN(2) == 0 {
					list = append(list, obj{"type": "storage", "node": node, "storage": name, "plugintype": "nfs", "content": "iso", "shared": 1, "status": "available", "disk": 1, "maxdisk": 2})
				}
			}
		}
		random.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
		f.data["/cluster/resources"] = list
		for _, r := range list {
			if r["vmid"] == nil {
				continue
			}
			from, to := fmt.Sprintf("/nodes/%v/%v/", r["node"], r["id"]), nodes[random.IntN(len(nodes))]
			for path, answer := range maps.Clone(f.data) {
				if rest, ok := strings.CutPrefix(path, from); ok {
					f.data[fmt.Sprintf("/nodes/%s/%v/%s", to, r["id"], rest)] = answer
				}
			}
			r["node"] = to
		}
		all := byMRN(t, discoverFake(t, f))

		up := nodes[random.IntN(len(nodes))]
		for _, m := range f.data["/cluster/status"].([]obj) {
			if m["type"] == "node" && m["name"] != up && random.IntN(2) == 0 {
				m["online"] = 0
			}
		}
		for _, r := range list {
			if r["vmid"] != nil && random.IntN(5) == 0 {
				r["status"] = stateUnknown
			}
		}
		res := discoverFake(t, f)
		sent := byMRN(t, res)
		said := map[string]bool{}
		for mrn, a := range sent {
			require.Contains(t, all, mrn, "round %d", round)
			assert.Equal(t, *all[mrn].Name, *a.Name, "round %d: %s is another asset now", round, mrn)
			said[mrn] = true
		}
		for _, p := range res.NotRead {
			require.Contains(t, all, p.Under, "round %d", round)
			require.False(t, said[p.Under], "round %d: %s is said twice", round, p.Under)
			said[p.Under] = true
		}
		for mrn := range all {
			require.True(t, said[mrn], "round %d: %s is listed by Proxmox and the run says nothing of it", round, mrn)
		}
	}
}

func TestGuestOfUnknownState(t *testing.T) {
	f := home(t)
	for _, r := range f.data["/cluster/resources"].([]obj) {
		if r["id"] == "qemu/101" || r["id"] == "lxc/102" {
			r["status"] = "unknown"
		}
	}
	res := discoverFake(t, f)
	require.Len(t, res.NotRead, 2)
	assert.Equal(t, "mrn://asset/virtual-machine/proxmox/home.101", res.NotRead[0].Under)
	assert.Equal(t, "mrn://asset/lxc-container/proxmox/home.102", res.NotRead[1].Under)
	assert.Equal(t, res.NotRead[0].Reason, res.NotRead[1].Reason, "Marmot shows one line for both")
	got := byMRN(t, res)
	assert.NotContains(t, got, res.NotRead[0].Under)
	assert.Contains(t, got, "mrn://asset/node/proxmox/pve1")
}

func TestAFailedReadFailsTheRun(t *testing.T) {
	for path := range home(t).data {
		if strings.HasPrefix(path, "/nodes/pve/") || strings.HasSuffix(path, "/status/current") ||
			slices.ContainsFunc([]string{"/disks/list", "/disks/zfs", "/apt/update", "/tasks", "/storage"}, func(s string) bool { return strings.HasPrefix(path, "/nodes/") && strings.HasSuffix(path, s) }) {
			continue
		}
		f := home(t)
		f.fail[path] = 500
		_, err := (&Source{}).Discover(t.Context(), f.config())
		// A 500 on these is how Proxmox says that the guest itself doesn't answer. Any other failure is Proxmox's own.
		if strings.Contains(path, "/agent/") || strings.HasSuffix(path, "/interfaces") {
			require.NoError(t, err, path)
			f.fail[path] = 596
			_, err = (&Source{}).Discover(t.Context(), f.config())
			assert.ErrorContains(t, err, "the node doesn't answer", path)
			continue
		}
		if assert.ErrorContains(t, err, "Proxmox answered 500", path) {
			assert.NotContains(t, err.Error(), canary)
		}
	}
}

// A guest can be removed or moved between the list and its own read.
func TestGuestGoesOrMovesMeanwhile(t *testing.T) {
	f := home(t)
	lists := 0
	f.fail["/nodes/pve2/qemu/103/config"] = 500
	f.before = func(path string) {
		if path == "/cluster/resources" {
			if lists++; lists == 2 {
				all := f.data["/cluster/resources"].([]obj)
				f.data["/cluster/resources"] = slices.DeleteFunc(slices.Clone(all), func(r obj) bool { return r["id"] == "qemu/103" })
			}
		}
	}
	got := byMRN(t, discoverFake(t, f))
	assert.NotContains(t, got, "mrn://asset/virtual-machine/proxmox/home.103")
	assert.Len(t, got, 10)

	f = home(t)
	f.fail["/nodes/pve2/qemu/103/config"] = 500
	f.data["/nodes/pve1/qemu/103/config"], f.data["/nodes/pve1/qemu/103/snapshot"] = obj{"name": "web"}, []obj{}
	lists = 0
	f.before = func(path string) {
		if path == "/cluster/resources" {
			if lists++; lists == 2 {
				for _, r := range f.data["/cluster/resources"].([]obj) {
					if r["id"] == "qemu/103" {
						r["node"] = "pve1"
					}
				}
			}
		}
	}
	got = byMRN(t, discoverFake(t, f))
	assert.Equal(t, "pve1", got["mrn://asset/virtual-machine/proxmox/home.103"].Metadata["node"])
}

// A token that can change things is the owner's choice: it is said and nothing is refused.
func TestATokenThatCanChangeThings(t *testing.T) {
	f := home(t)
	_, res := read[nodesStatus](t, f, toolNode, nil)
	assert.Empty(t, res.Warnings)
	strong := auditor()
	strong["VM.PowerMgmt"] = 1
	for _, given := range []obj{rights(strong), with(rights(auditor()), "/vms/101", obj{"VM.Config.Disk": 0})} {
		f.data["/access/permissions"] = given
		var said bytes.Buffer
		old := log.Logger
		log.Logger = zerolog.New(&said)
		res := discoverFake(t, f)
		log.Logger = old
		assert.Len(t, res.Assets, 11)
		assert.Contains(t, said.String(), "root@pam!marmot can change your Proxmox")
		_, tool := read[nodesStatus](t, f, toolNode, nil)
		require.Len(t, tool.Warnings, 1)
		assert.Contains(t, tool.Warnings[0], "We recommend one that only reads")
	}
}

func TestGuestWithoutAnAnswer(t *testing.T) {
	f := home(t)
	f.fail["/nodes/pve1/qemu/101/agent/get-host-name"] = 500
	f.fail["/nodes/pve1/lxc/102/interfaces"] = 500
	res := discoverFake(t, f)
	got := byMRN(t, res)
	assert.NotContains(t, got["mrn://asset/virtual-machine/proxmox/home.101"].Metadata, "hostname")
	assert.NotContains(t, got["mrn://asset/lxc-container/proxmox/home.102"].Metadata, "addresses")
	assert.NotContains(t, strings.Join(edges(res), "\n"), "home.101 CONTAINS")

	// Proxmox VE 8 has no such privilege, so no agent is asked.
	f = home(t)
	role := auditor()
	delete(role, privilegeAgent)
	f.data["/access/permissions"] = rights(role)
	discoverFake(t, f)
	assert.NotContains(t, strings.Join(f.calls, " "), "/agent/")
}

// Only a Docker pipeline can say what a guest's Docker is called, so the link follows its host name and zone exactly.
func TestDockerLinks(t *testing.T) {
	target := func(extra obj) string {
		for _, e := range discoverFake(t, home(t), extra).Lineage {
			if strings.HasSuffix(e.Source, ".101") {
				return e.Target
			}
		}
		return ""
	}
	want := pluginsdk.BaseConfig{Zone: "shed"}.AssetMRN("Host", "Docker", "Media.home.example")
	assert.Equal(t, want, target(obj{"zone": "shed"}))
	assert.Equal(t, want, target(obj{"zone": "home", "docker_zone": "shed"}))
	assert.Equal(t, "mrn://asset/host/docker/media.home.example", target(obj{"zone": "home", "docker_zone": "-"}))

	f := home(t)
	f.guest(kindCT, "pve1", "106", "DNS", "running", nil, nil)
	assert.NotContains(t, strings.Join(edges(discoverFake(t, f)), "\n"), "docker/dns", "two guests with one host name")
}

func TestOddNames(t *testing.T) {
	f := newFake(t)
	f.data["/cluster/status"] = []obj{{"type": "cluster", "name": "Haus & Hof/1"}, {"type": "node", "name": "pve.1 ü", "online": 1}}
	escaped := "pve.1%20%C3%BC"
	f.node(escaped)
	f.data["/cluster/resources"] = []obj{
		{"type": "storage", "node": "pve.1 ü", "storage": "NAS", "shared": 1, "plugintype": "nfs"},
		{"type": "storage", "node": "pve.1 ü", "storage": "nas", "shared": 1, "plugintype": "cifs"},
	}
	f.guest(kindVM, "pve.1 ü", "100", "../../../access/users?x=1#%2e \"quoted\" <b>", "running", obj{"scsi0": "nas:vm-100-disk-0"}, nil)
	for _, p := range []string{"config", "snapshot"} {
		f.data["/nodes/"+escaped+"/qemu/100/"+p] = f.data["/nodes/pve.1 ü/qemu/100/"+p]
	}
	res := discoverFake(t, f)
	assert.Len(t, byMRN(t, res), 4)
	var from []string
	for _, e := range res.Lineage {
		if e.Type == edgeDependsOn {
			from = append(from, e.Source)
		}
	}
	require.Len(t, from, 1)
	assert.Equal(t, "nas", *byMRN(t, res)[from[0]].Name, "the exact name, not the one that differs in case")
	assert.Equal(t, res, discoverFake(t, f))
}

func with(m obj, key string, value any) obj {
	m[key] = value
	return m
}

func TestAccess(t *testing.T) {
	f := home(t)
	for name, tc := range map[string]struct {
		rights obj
		says   string
	}{
		"nothing given yet":  {obj{}, "can't read everything yet"},
		"without storage":    {rights(obj{"Sys.Audit": 1, "VM.Audit": 1}), "can't read everything yet"},
		"not below the root": {rights(obj{"Sys.Audit": 0, "VM.Audit": 0, "Datastore.Audit": 0}), "can't read everything yet"},
	} {
		f.data["/access/permissions"] = tc.rights
		_, err := (&Source{}).Discover(t.Context(), f.config())
		require.ErrorContains(t, err, tc.says, name)
		assert.ErrorContains(t, err, "root@pam!marmot", name)
	}
	_, err := (&Source{}).Discover(t.Context(), f.config(obj{"token": "root@pam!marmot=" + canary}))
	require.ErrorContains(t, err, "doesn't accept the token root@pam!marmot")
	assert.NotContains(t, err.Error(), canary)
}

// Nothing that can hold a secret leaves the plugin.
func TestNoSecretInTheCatalog(t *testing.T) {
	f := home(t)
	data, err := json.Marshal(discoverFake(t, f))
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	assert.NotContains(t, string(data), secret)
}

func TestBuiltBinary(t *testing.T) {
	bin := plugintest.Build(t, "..")
	meta, err := bin.Meta(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "proxmox", meta.ID)
	assert.NotEmpty(t, meta.MarmotVersion)
	for _, s := range meta.AssetSchemas {
		for _, field := range s.Fields {
			assert.NotEmpty(t, field.Description, s.DisplayName+"."+field.Name)
		}
	}
	res, err := bin.Discover(t.Context(), home(t).config())
	require.NoError(t, err)
	assert.Len(t, res.Assets, 11)
}
