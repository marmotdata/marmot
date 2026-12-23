package proxmox

import (
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pve2Off(f *fakeProxmox) { f.data["/cluster/status"].([]obj)[1]["online"] = 0 }

func names(res *pluginsdk.DiscoveryResult, mrn string) bool {
	return slices.ContainsFunc(res.NotRead, func(p pluginsdk.NotRead) bool { return p.Under == mrn })
}

// Marmot knows what is in an unread node only from earlier runs. A guest that moved there since the last one is still filed under the node it left, which was read, so it has to be named itself or it is taken for removed.
func TestAttackGuestThatMovedBeforeTheNodeWentOff(t *testing.T) {
	f := home(t)
	res := discoverFake(t, f)
	const guest, old = "mrn://asset/lxc-container/proxmox/home.102", "mrn://asset/node/proxmox/pve1"
	require.Contains(t, res.Lineage, pluginsdk.LineageEdge{Source: old, Target: guest, Type: edgeContains}, "the last run saw it on pve1")

	setEntry(f, "lxc/102", "node", "pve2")
	setEntry(f, "lxc/102", "status", stateUnknown)
	pve2Off(f)
	res = discoverFake(t, f)
	_, sent := byMRN(t, res)[guest]
	assert.True(t, sent || names(res, guest), "Proxmox lists it on pve2, and the run says nothing of it: %v", res.NotRead)
}

// Two shared storages whose names differ only in case, each on one node. Which one gets the plain name must not depend on which node is up.
func TestAttackStorageNamesWhileANodeIsOff(t *testing.T) {
	f := home(t)
	shared := func(node, name, export string) obj {
		return obj{"type": "storage", "id": "storage/" + node + "/" + name, "node": node, "storage": name, "plugintype": "nfs", "content": "iso", "shared": 1, "status": "available", "disk": 1, "maxdisk": 2}
	}
	f.data["/cluster/resources"] = append(f.data["/cluster/resources"].([]obj), shared("pve2", "Media", ""), shared("pve1", "media", ""))
	f.data["/storage"] = append(f.data["/storage"].([]obj), obj{"storage": "Media", "server": "192.0.2.6", "export": "/films"}, obj{"storage": "media", "server": "192.0.2.7", "export": "/music"})
	of := func(res *pluginsdk.DiscoveryResult) map[string]string {
		out := map[string]string{}
		for _, a := range res.Assets {
			if a.Type == typeStorage && strings.EqualFold(*a.Name, "media") {
				out[*a.Name] = *a.MRN
			}
		}
		return out
	}
	before := of(discoverFake(t, f))
	require.Len(t, before, 2)
	pve2Off(f)
	assert.Equal(t, before["media"], of(discoverFake(t, f))["media"], "the storage of the node that is up took over the asset of the other")
}

// A template on a node that is off and its clone on one that is up, and the other way round.
func TestAttackCloneOfATemplateOnANodeThatIsOff(t *testing.T) {
	f := home(t)
	setEntry(f, "qemu/105", "node", "pve1")
	for path, answer := range f.data {
		if rest, ok := strings.CutPrefix(path, "/nodes/pve2/qemu/105/"); ok {
			f.data["/nodes/pve1/qemu/105/"+rest] = answer
		}
	}
	pve2Off(f)
	res := discoverFake(t, f)
	assert.True(t, names(res, "mrn://asset/node/proxmox/pve2"))
	assert.Equal(t, []any{float64(9000)}, byMRN(t, res)["mrn://asset/virtual-machine/proxmox/home.105"].Metadata["cloned_from"])
	for _, e := range res.Lineage {
		assert.NotContains(t, e.Source, "9000", "Marmot keeps that link by its unread end")
	}
}

// A guest that moves, or goes, while the run reads.
func TestAttackGuestMovesDuringTheRead(t *testing.T) {
	const guest = "mrn://asset/lxc-container/proxmox/home.102"
	for name, tc := range map[string]struct {
		move  func(f *fakeProxmox)
		named bool
	}{
		"to a node that is off": {func(f *fakeProxmox) {
			setEntry(f, "lxc/102", "node", "pve2")
			setEntry(f, "lxc/102", "status", stateUnknown)
		}, true},
		"removed": {func(f *fakeProxmox) {
			f.data["/cluster/resources"] = slices.DeleteFunc(slices.Clone(f.data["/cluster/resources"].([]obj)), func(r obj) bool { return r["id"] == "lxc/102" })
		}, false},
	} {
		f := home(t)
		pve2Off(f)
		f.before = func(path string) {
			if path == "/nodes/pve1/lxc/102/config" {
				f.fail[path] = 500
				tc.move(f)
			}
		}
		res := discoverFake(t, f)
		assert.NotContains(t, byMRN(t, res), guest, name)
		assert.Equal(t, tc.named, names(res, guest), name)
	}
}

// Every reason is a full sentence, one per node, and every part is a proper MRN in the pipeline's zone.
func TestAttackPartsAreNamedAsTheAssetsAre(t *testing.T) {
	f := home(t)
	all := discoverFake(t, f, obj{"zone": "attic"})
	pve2Off(f)
	setEntry(f, "qemu/101", "status", stateUnknown)
	res := discoverFake(t, f, obj{"zone": "attic"})
	require.Len(t, res.NotRead, 7, "the guest of unknown state, the node and the five it holds")
	known := byMRN(t, all)
	for _, p := range res.NotRead {
		assert.Contains(t, known, p.Under)
		assert.True(t, strings.HasSuffix(p.Reason, "."))
	}
}
