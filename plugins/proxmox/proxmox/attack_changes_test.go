package proxmox

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func marmotAt(t *testing.T, m machine) {
	old := thisMachine
	t.Cleanup(func() { thisMachine = old })
	thisMachine = func() machine { return m }
}

func setEntry(f *fakeProxmox, id, key string, value any) {
	for _, r := range f.data["/cluster/resources"].([]obj) {
		if r["id"] == id {
			r[key] = value
		}
	}
}

// Proxmox's PVE::LXC::vm_reboot calls vm_stop with kill_after_timeout set, so lxc-stop runs without --nokill and a container that is slow to shut down is killed. Whoever approves has to be told, or the restart made another way.
func TestAttackContainerRestartIsForced(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	_, err = run(t, f, toolRestart, "102", plan.Precondition)
	require.NoError(t, err)
	for _, post := range f.posts {
		if strings.HasSuffix(post, "/lxc/102/status/reboot") {
			assert.Contains(t, strings.ToLower(plan.Summary+strings.Join(plan.Warnings, " ")), "force", "Proxmox kills a container that isn't down after the timeout of a reboot")
		}
	}
}

// Marmot reads FailedPrecondition from a change as "the target changed after it was planned", which says nothing was run. Once the change is sent, no error may carry it.
func TestAttackAChangeThatWasSentIsNotStale(t *testing.T) {
	for name, tc := range map[string]struct{ tool, guest, exit, after string }{
		"a shutdown that timed out":             {toolStop, "101", "VM quit/powerdown failed - got timeout", "running"},
		"a restart that left the guest down":    {toolRestart, "102", "startup for container '102' failed", "stopped"},
		"a shutdown that failed, guest is down": {toolStop, "101", "storage 'nas' is not online", "stopped"},
		"a start that failed":                   {toolStart, "105", "start failed: QEMU exited with code 1", "stopped"},
	} {
		f := changeable(t)
		f.exit = tc.exit
		f.afterPost = func(_ string, state obj) { state["status"] = tc.after }
		plan, err := planOf(t, f, tc.tool, tc.guest)
		require.NoError(t, err, name)
		_, err = run(t, f, tc.tool, tc.guest, plan.Precondition)
		require.Len(t, f.posts, 1, name)
		require.Error(t, err, name)
		assert.NotEqual(t, codes.FailedPrecondition, status.Code(err), "%s: %v", name, err)
		assert.NotEqual(t, codes.PermissionDenied, status.Code(err), name)
	}
}

// A task that failed before it asked the guest anything must not be told as a guest that hangs.
func TestAttackShutdownThatWasNeverAsked(t *testing.T) {
	for _, exit := range []string{"can't lock file '/var/lock/qemu-server/lock-101.conf' - got timeout", "VM is locked (backup)", "VM is paused - cannot shutdown"} {
		f := changeable(t)
		f.exit = exit
		f.afterPost = func(string, obj) {}
		plan, err := planOf(t, f, toolStop, "101")
		require.NoError(t, err)
		_, err = run(t, f, toolStop, "101", plan.Precondition)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "It was asked to", exit)
		assert.NotContains(t, err.Error(), "within 70 seconds", exit)
	}
}

// The list of the cluster is some seconds old, and the guest's own status is not. The guest that Marmot surely runs in is refused whatever the list says.
func TestAttackMarmotsGuestInAnOldList(t *testing.T) {
	for name, m := range map[string]machine{"by disk": {container: "102"}, "by network": {macs: []string{"bc:24:11:00:00:02"}}, "perhaps": {maybeContainer: true}} {
		marmotAt(t, m)
		f := changeable(t)
		setEntry(f, "lxc/102", "status", "stopped")
		_, err := planOf(t, f, toolStop, "102")
		assert.Error(t, err, name)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
	}
}

// A number that can't be Marmot's guest is a slip, and must not switch off the question for the guest that may be. One of a larger guest can be right, with Marmot in a machine inside it, so whoever approves is told.
func TestAttackWrongMarmotGuest(t *testing.T) {
	marmotAt(t, machine{maybeVM: true, cpus: 1})
	for name, told := range map[string]string{"no such guest": "999", "a stopped guest": "105", "a guest with other processors": "101"} {
		f := changeable(t)
		plan, err := planOf(t, f, toolStop, "103", obj{"tools": obj{"token": toolsToken, "marmot_guest": told}})
		if told == "101" {
			require.NoError(t, err, name)
			assert.Contains(t, strings.Join(plan.Warnings, " "), "If it runs in this guest, it goes down with it", name)
			continue
		}
		assert.Error(t, err, name)
	}
}

// Marmot in a machine inside a machine sees the processors or the disk of the inner one, which rules nothing out about the outer one.
func TestAttackMarmotNested(t *testing.T) {
	vm := &resource{Type: kindVM, VMID: 101, Status: "running"}
	conf := &guestConfig{Cores: 8}
	const inVM = "flags : fpu hypervisor"
	_, perhaps := seeMachine(inVM, "6.8.0-generic", "0-1", "", nil).isIn(vm, conf, "running")
	assert.True(t, perhaps, "a small machine, such as minikube, inside the guest")
	_, perhaps = seeMachine(inVM, "7.0.4-1-pve", "0-7", "1 2 0:9 / / rw - zfs rpool/data/subvol-102-disk-0 rw", nil).isIn(vm, conf, "running")
	assert.True(t, perhaps, "a container of a Proxmox that is itself a guest")
}

// Looking up the rights takes time, which must not make the guest look restarted.
func TestAttackSlowRightsKeepAPlan(t *testing.T) {
	f := changeable(t)
	slow := false
	f.before = func(path string) {
		if slow && path == "/access/permissions" {
			time.Sleep(11500 * time.Millisecond)
		}
	}
	plan, err := planOf(t, f, toolStop, "102")
	require.NoError(t, err)
	slow = true
	_, err = run(t, f, toolStop, "102", plan.Precondition)
	assert.NoError(t, err)
}

// A guest suspended to disk is stopped with a lock that no task will ever take away, so waiting is no advice.
func TestAttackSuspendedToDisk(t *testing.T) {
	f := changeable(t)
	f.data["/nodes/pve2/qemu/105/status/current"].(obj)["lock"] = "suspended"
	_, err := planOf(t, f, toolStart, "105")
	if err != nil {
		assert.NotContains(t, err.Error(), "Wait until that is done")
	}
}

// A post whose answer is lost or broken may have made the change. The code has to be one Marmot reads as unknown, and never as refused, stale or plainly failed.
func TestAttackAPostWithoutAGoodAnswer(t *testing.T) {
	for _, code := range []int{500, 502, 595, 596, 599} {
		f := changeable(t)
		plan, err := planOf(t, f, toolStop, "101")
		require.NoError(t, err)
		f.fail["/nodes/pve1/qemu/101/status/shutdown"] = code
		_, err = run(t, f, toolStop, "101", plan.Precondition)
		require.Error(t, err)
		assert.Contains(t, []codes.Code{codes.Unknown, codes.Unavailable, codes.Internal, codes.DeadlineExceeded}, status.Code(err), http.StatusText(code))
	}
}

// Nothing the plugin says or logs around a change holds a secret, whatever Proxmox answers.
func TestAttackNoSecretAroundAChange(t *testing.T) {
	var logged bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = old })
	for _, exit := range []string{"OK", "WARNINGS: 1 " + canary, canary} {
		for tool, guest := range map[string]string{toolStop: "101", toolStart: "105", toolRestart: "102"} {
			f := changeable(t)
			f.exit = exit
			state := f.data[map[string]string{"101": "/nodes/pve1/qemu/101", "105": "/nodes/pve2/qemu/105", "102": "/nodes/pve1/lxc/102"}[guest]+"/status/current"].(obj)
			state["args"], state["running-qemu"] = canary, canary
			plan, err := planOf(t, f, tool, guest)
			require.NoError(t, err)
			f.afterPost = func(_ string, state obj) { state["status"], state["qmpstatus"] = canary+" x", canary }
			res, err := run(t, f, tool, guest, plan.Precondition)
			said, _ := json.Marshal([]any{plan, res})
			text := string(said) + logged.String()
			if err != nil {
				text += err.Error()
			}
			for _, s := range []string{canary, secret, toolsSecret} {
				assert.NotContains(t, text, s, tool+" "+exit)
			}
		}
	}
}
