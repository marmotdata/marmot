package proxmox_test

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/plugins/proxmox/proxmox"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// pve is the tester's own server, written from Proxmox's published API description before reading the plugin's tests.
type pve struct {
	*httptest.Server
	mu      sync.Mutex
	answers map[string]http.HandlerFunc
	calls   []string
	tokens  []string
}

const testToken = "root@pam!marmot=11111111-2222-3333-4444-TOKENSECRET55"

const auditor = `{"Sys.Audit":1,"VM.Audit":1,"VM.GuestAgent.Audit":1,"Datastore.Audit":1,"SDN.Audit":1,"Pool.Audit":1,"Mapping.Audit":1}`

func newPVE(t *testing.T) *pve {
	p := &pve{answers: map[string]http.HandlerFunc{}}
	p.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI())
		p.tokens = append(p.tokens, r.Header.Get("Authorization"))
		h := p.answers[strings.TrimPrefix(r.URL.Path, "/api2/json")]
		p.mu.Unlock()
		if h == nil {
			w.WriteHeader(501)
			return
		}
		h(w, r)
	}))
	p.Config.ErrorLog = log.New(io.Discard, "", 0)
	p.StartTLS()
	t.Cleanup(p.Close)

	all := `{"/":` + auditor + `,"/access":` + auditor + `,"/access/groups":` + auditor + `,"/nodes":` + auditor + `,"/pool":` + auditor + `,"/sdn":` + auditor + `,"/storage":` + auditor + `,"/vms":` + auditor + `}`
	p.data("/access/permissions", all)
	p.data("/cluster/status", `[{"id":"node/pve","name":"pve","type":"node","online":1,"local":1,"nodeid":0,"ip":"192.0.2.2","level":""}]`)
	p.data("/cluster/resources", `[
	 {"id":"qemu/100","type":"qemu","vmid":100,"node":"pve","name":"media","status":"running","template":0,"uptime":10,"cpu":0.1,"maxcpu":2,"mem":1,"maxmem":2147483648,"disk":0,"maxdisk":34359738368},
	 {"id":"lxc/101","type":"lxc","vmid":101,"node":"pve","name":"dns","status":"running","template":0,"uptime":10,"maxmem":536870912},
	 {"id":"node/pve","type":"node","node":"pve","status":"online"},
	 {"id":"storage/pve/local-lvm","type":"storage","storage":"local-lvm","node":"pve","status":"available","shared":0,"plugintype":"lvmthin","content":"rootdir,images","disk":10,"maxdisk":100},
	 {"id":"storage/pve/nas","type":"storage","storage":"nas","node":"pve","status":"available","shared":1,"plugintype":"nfs","content":"backup","disk":10,"maxdisk":100}]`)
	p.data("/storage", `[{"storage":"local-lvm","type":"lvmthin","vgname":"pve","thinpool":"data","content":"rootdir,images"},{"storage":"nas","type":"nfs","server":"nas.lan","export":"/tank/pve","path":"/mnt/pve/nas","content":"backup"}]`)
	p.data("/cluster/backup-info/not-backed-up", `[]`)
	p.data("/nodes/pve/status", `{"pveversion":"pve-manager/9.3.1/abc","uptime":100,"cpu":0.1,"loadavg":["0.10","0.20","0.30"],"cpuinfo":{"model":"N100","cpus":4},"memory":{"total":1000,"used":500},"rootfs":{"total":100,"used":10}}`)
	p.data("/nodes/pve/qemu/100/config", `{"name":"media","agent":"1","cores":2,"sockets":1,"memory":"2048","ostype":"l26","onboot":1,"scsi0":"local-lvm:vm-100-disk-0,size=32G","net0":"virtio=BC:24:11:AA:BB:CC,bridge=vmbr0","digest":"x"}`)
	p.data("/nodes/pve/qemu/100/snapshot", `[{"name":"current","description":"You are here!","running":1}]`)
	p.data("/nodes/pve/qemu/100/agent/get-host-name", `{"result":{"host-name":"media-host"}}`)
	p.data("/nodes/pve/qemu/100/agent/network-get-interfaces", `{"result":[{"name":"ens18","hardware-address":"bc:24:11:aa:bb:cc","ip-addresses":[{"ip-address":"192.0.2.50","ip-address-type":"ipv4","prefix":24}]}]}`)
	p.data("/nodes/pve/lxc/101/config", `{"hostname":"dns","ostype":"debian","memory":512,"rootfs":"local-lvm:vm-101-disk-0,size=8G","net0":"name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:01,ip=dhcp,type=veth","unprivileged":1}`)
	p.data("/nodes/pve/lxc/101/snapshot", `[{"name":"current","description":"You are here!"}]`)
	p.data("/nodes/pve/lxc/101/interfaces", `[{"name":"eth0","hwaddr":"bc:24:11:00:00:01","hardware-address":"bc:24:11:00:00:01","inet":"192.0.2.53/24","ip-addresses":[{"ip-address":"192.0.2.53","ip-address-type":"inet","prefix":24}]}]`)
	p.data("/nodes/pve/storage", `[{"storage":"local-lvm","type":"lvmthin","active":1,"enabled":1,"used":10,"total":100},{"storage":"nas","type":"nfs","active":1,"enabled":1,"shared":1,"used":10,"total":100}]`)
	p.data("/nodes/pve/storage/nas/content", `[]`)
	p.data("/nodes/pve/storage/local-lvm/content", `[]`)
	p.data("/nodes/pve/disks/list", `[{"devpath":"/dev/sda","model":"X","size":1,"health":"PASSED","used":"LVM"}]`)
	p.data("/nodes/pve/disks/zfs", `[]`)
	p.data("/nodes/pve/apt/update", `[]`)
	p.data("/nodes/pve/tasks", `[]`)
	return p
}

func (p *pve) set(path string, h http.HandlerFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[path] = h
}

func (p *pve) data(path, body string) { p.raw(path, 200, `{"data":`+body+`}`) }

func (p *pve) raw(path string, status int, body string) {
	p.set(path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = io.WriteString(w, body) })
}

func (p *pve) hang(path string) {
	p.set(path, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
}

// resources changes the resource list by plain text replacement, so a test shows only what differs.
func (p *pve) edit(path, old, now string) {
	p.mu.Lock()
	h := p.answers[path]
	p.mu.Unlock()
	rec := httptest.NewRecorder()
	h(rec, nil)
	body := rec.Body.String()
	if !strings.Contains(body, old) {
		panic("nothing to replace: " + old)
	}
	p.raw(path, 200, strings.ReplaceAll(body, old, now))
}

var fingerprintForm = regexp.MustCompile(`(?:[0-9A-F]{2}:){31}[0-9A-F]{2}`)

func (p *pve) config(t *testing.T) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"host": p.URL, "token": testToken}
	p.mu.Lock()
	before := len(p.calls)
	p.mu.Unlock()
	_, err := (&proxmox.Source{}).Discover(context.Background(), raw)
	if err == nil {
		t.Fatal("an unknown certificate was trusted")
	}
	raw["certificate_fingerprint"] = fingerprintForm.FindString(err.Error())
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.calls) != before {
		t.Fatalf("requests before the certificate was trusted: %v", p.calls[before:])
	}
	return raw
}

func (p *pve) discover(t *testing.T) (*pluginsdk.DiscoveryResult, error) {
	raw := p.config(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	return (&proxmox.Source{}).Discover(ctx, raw)
}

func (p *pve) tool(t *testing.T, name string, params map[string]any) (*pluginsdk.ToolResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	return (&proxmox.Source{}).ExecuteTool(ctx, p.config(t), pluginsdk.ToolRequest{Tool: name, Params: params, Identity: "user:t", Origin: "task_run:1"})
}

func find(r *pluginsdk.DiscoveryResult, assetType, tail string) *pluginsdk.Asset {
	for i := range r.Assets {
		if a := &r.Assets[i]; a.Type == assetType && strings.HasSuffix(*a.MRN, tail) {
			return a
		}
	}
	return nil
}

func hasEdge(r *pluginsdk.DiscoveryResult, source, target string) bool {
	for _, e := range r.Lineage {
		if strings.HasSuffix(e.Source, source) && strings.HasSuffix(e.Target, target) {
			return true
		}
	}
	return false
}

func text(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "UNENCODABLE " + err.Error()
	}
	return string(b)
}
