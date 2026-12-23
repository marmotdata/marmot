package proxmox

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two things the plugin's own random test leaves out: nodes left out in the settings, and a guest that goes or moves while the run reads. Whatever is neither sent nor named has to be gone or left out on purpose.
func TestAttackNothingUnsaidWhileThingsChange(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 11)) //nolint:gosec // G404: a test that repeats
	nodes := []string{"pve1", "pve2", "pve3"}
	for round := range 200 {
		f := home(t)
		f.node("pve3")
		f.data["/cluster/status"] = append(f.data["/cluster/status"].([]obj), obj{"type": "node", "name": "pve3", "online": 1})
		list := f.data["/cluster/resources"].([]obj)
		for _, name := range []string{"Media", "media"} {
			for _, node := range nodes {
				if random.IntN(2) == 0 {
					list = append(list, obj{"type": "storage", "node": node, "storage": name, "plugintype": "nfs", "shared": 1, "disk": 1, "maxdisk": 2})
				}
			}
		}
		f.data["/cluster/resources"] = list
		order := random.Perm(3)
		up, other, skipped := nodes[order[0]], nodes[order[1]], nodes[order[2]]
		off := random.IntN(2) == 0
		for _, m := range f.data["/cluster/status"].([]obj) {
			if m["name"] == other && off {
				m["online"] = 0
			}
		}
		for _, r := range list {
			if r["vmid"] == nil {
				continue
			}
			to := nodes[random.IntN(3)]
			for path, answer := range f.data {
				if rest, ok := strings.CutPrefix(path, fmt.Sprintf("/nodes/%v/%v/", r["node"], r["id"])); ok {
					for _, n := range nodes {
						f.data[fmt.Sprintf("/nodes/%s/%v/%s", n, r["id"], rest)] = answer
					}
				}
			}
			r["node"] = to
			if to == other && off {
				r["status"] = stateUnknown
			}
		}
		extra := obj{"skip_nodes": []string{skipped}}

		// One guest of the node that is up goes, or moves to the other, once its settings are asked for.
		var victim string
		for _, r := range list {
			if r["vmid"] != nil && r["node"] == up && victim == "" {
				victim = r["id"].(string)
			}
		}
		goes := random.IntN(2) == 0
		if victim != "" {
			f.before = func(path string) {
				if path != "/nodes/"+up+"/"+victim+"/config" || f.fail[path] != 0 {
					return
				}
				f.fail[path] = 500
				if goes {
					f.data["/cluster/resources"] = slices.DeleteFunc(slices.Clone(list), func(r obj) bool { return r["id"] == victim })
					return
				}
				setEntry(f, victim, "node", other)
				if off {
					setEntry(f, victim, "status", stateUnknown)
				}
			}
		}
		res := discoverFake(t, f, extra)
		sent := byMRN(t, res)
		for _, r := range list {
			if r["vmid"] == nil {
				continue
			}
			kind := map[string]string{kindVM: "virtual-machine", kindCT: "lxc-container"}[r["type"].(string)]
			mrn := fmt.Sprintf("mrn://asset/%s/proxmox/home.%v", kind, r["vmid"])
			_, isSent := sent[mrn]
			said := isSent || names(res, mrn)
			gone := goes && r["id"] == victim
			assert.False(t, isSent && names(res, mrn), "round %d: %s twice", round, mrn)
			assert.Equal(t, r["node"] != skipped && !gone, said, "round %d: %s on %v (up %s, other %s off %v, skipped %s)", round, mrn, r["node"], up, other, off, skipped)
		}
		require.False(t, t.Failed(), "stop at the first")
	}
}
