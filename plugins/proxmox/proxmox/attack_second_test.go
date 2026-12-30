package proxmox_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/plugins/proxmox/proxmox"
)

// A part that is named as not read must not also be a source of problems: half-decoded rows are no finding.
func TestAttackNoProblemFromAPartNotRead(t *testing.T) {
	for path, body := range map[string]string{
		"/nodes/pve/disks/zfs": `[{"name":"rpool","health":{"state":"ONLINE"}}]`,
		"/nodes/pve/storage":   `[{"storage":"nas","type":"nfs","active":1,"used":95,"total":"x"},{"storage":["usb"]}]`,
	} {
		p := newPVE(t)
		p.data(path, body)
		out, err := p.tool(t, "node_status", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out.Output), `"problems":[]`) {
			t.Errorf("%s was not read, yet: %s | %s", path, out.Summary, out.Output)
		}
	}
}

// The newest run is one of several guests that may not include this one; the guest's own run just before it failed.
func TestAttackOwnFailedBackupIsNotHidden(t *testing.T) {
	p := newPVE(t)
	now := time.Now().Unix()
	p.data("/nodes/pve/tasks", fmt.Sprintf(`[{"type":"vzdump","id":"","starttime":%d,"endtime":%d,"status":"OK"},{"type":"vzdump","id":"100","starttime":%d,"endtime":%d,"status":"job errors"}]`, now-100, now-90, now-200, now-190))
	out, err := p.tool(t, "guest_status", map[string]any{"name": "100"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out.Output), "failed") {
		t.Errorf("the guest's own backup failed and the answer has no word of it: %s", out.Summary)
	}
}

func TestAttackNoBackupRunIsSaid(t *testing.T) {
	p := newPVE(t)
	out, err := p.tool(t, "guest_status", map[string]any{"name": "100"})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(out.Summary, string(out.Output))
	if !strings.Contains(out.Summary, "backup") {
		t.Errorf("no backup task was found and nothing says so: %s", out.Summary)
	}
}

// The README tells people to give each of two servers whose nodes share a name its own zone.
func TestAttackZoneKeepsTwoClustersApart(t *testing.T) {
	p := newPVE(t)
	p.data("/cluster/status", `[{"type":"cluster","name":"home","quorate":1},{"type":"node","name":"pve","online":1}]`)
	raw := p.config(t)
	seen := map[string]bool{}
	for _, name := range []string{"one", "two"} {
		raw["zone"] = name
		r, err := (&proxmox.Source{}).Discover(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Assets {
			if seen[*a.MRN] {
				t.Errorf("both clusters send %s", *a.MRN)
			}
			seen[*a.MRN] = true
		}
	}
}

// A container has no agent: its addresses come from the node, so silence there is the node's.
func TestAttackHangingContainerRead(t *testing.T) {
	t.Parallel()
	p := newPVE(t)
	p.hang("/nodes/pve/lxc/101/interfaces")
	r, err := p.discover(t)
	if err == nil && find(r, "LXC Container", ".101").Metadata["addresses"] == nil {
		t.Error("the node didn't answer about a container, and the run succeeded without its addresses")
	}
}
