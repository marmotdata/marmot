package proxmox

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// canary is planted wherever Proxmox could return a secret. It must never come out of the plugin.
	canary = "MARMOT_CANARY_7f3a91"
	secret = "11111111-2222-3333-4444-555555555555"
	// toolsToken is the token for changes, whose secret must not come out either.
	toolsSecret = "99999999-2222-3333-4444-555555555555"
	toolsToken  = "root@pam!marmot-tools=" + toolsSecret
)

type obj = map[string]any

// call is one call the plugin may make: its path in the published API description, the query keys it may carry, and the fields of its answer the plugin reads.
type call struct {
	path   string
	query  []string
	fields []string
}

// allowed is every call there is. The fake refuses any other, and TestPublishedAPI holds the list against Proxmox's own description.
var allowed = []call{
	{"/access/permissions", []string{"path"}, nil},
	{"/nodes/{node}/qemu/{vmid}/status/current", nil, []string{"status", "qmpstatus", "lock", "uptime", "ha"}},
	{"/nodes/{node}/lxc/{vmid}/status/current", nil, []string{"status", "lock", "uptime", "ha"}},
	{"/nodes/{node}/tasks/{upid}/status", nil, []string{"status", "exitstatus"}},
	{"/cluster/status", nil, []string{"type", "name", "online"}},
	{"/cluster/resources", nil, []string{"type", "node", "vmid", "name", "status", "template", "tags", "pool", "hastate", "lock", "uptime", "cpu", "maxcpu", "mem", "maxmem", "disk", "maxdisk", "storage", "plugintype", "content", "shared"}},
	{"/cluster/backup-info/not-backed-up", nil, []string{"vmid"}},
	{"/storage", nil, []string{"storage"}},
	{"/nodes/{node}/status", nil, []string{"pveversion", "uptime", "cpu", "loadavg", "cpuinfo", "memory", "rootfs"}},
	{"/nodes/{node}/storage", []string{"enabled"}, []string{"storage", "type", "active", "shared", "used", "total"}},
	{"/nodes/{node}/disks/list", nil, []string{"devpath", "model", "size", "health", "used"}},
	{"/nodes/{node}/disks/zfs", nil, []string{"name", "health"}},
	{"/nodes/{node}/apt/update", nil, nil},
	{"/nodes/{node}/tasks", []string{"errors", "since", "limit", "typefilter", "source"}, []string{"upid", "type", "id", "starttime", "endtime", "status"}},
	{"/nodes/{node}/qemu/{vmid}/config", []string{"current"}, []string{"name", "ostype", "cores", "sockets", "memory", "onboot", "template", "protection", "agent", "digest", "vcpus", "hotplug", "scsi[n]", "net[n]", "efidisk0", "tpmstate0"}},
	{"/nodes/{node}/lxc/{vmid}/config", []string{"current"}, []string{"hostname", "ostype", "cores", "memory", "onboot", "template", "protection", "unprivileged", "rootfs", "mp[n]", "net[n]"}},
	{"/nodes/{node}/qemu/{vmid}/snapshot", nil, []string{"name", "snaptime", "vmstate"}},
	{"/nodes/{node}/lxc/{vmid}/snapshot", nil, []string{"name", "snaptime"}},
	{"/nodes/{node}/lxc/{vmid}/interfaces", nil, []string{"name", "hardware-address", "ip-addresses"}},
	{"/nodes/{node}/qemu/{vmid}/agent/get-host-name", nil, nil},
	{"/nodes/{node}/qemu/{vmid}/agent/network-get-interfaces", nil, nil},
}

// changes is every call that changes something, with the fields it may carry.
var changes = []call{
	{"/nodes/{node}/qemu/{vmid}/status/start", nil, nil}, {"/nodes/{node}/lxc/{vmid}/status/start", nil, nil},
	{"/nodes/{node}/qemu/{vmid}/status/shutdown", []string{"timeout"}, nil}, {"/nodes/{node}/lxc/{vmid}/status/shutdown", []string{"timeout"}, nil},
	// The reboot of a container is left out, because it kills one that is slow to shut down.
	{"/nodes/{node}/qemu/{vmid}/status/reboot", []string{"timeout"}, nil},
}

func init() {
	// Where the tests run must not decide what they find.
	thisMachine = func() machine { return machine{} }
}

var placeholder = regexp.MustCompile(`\\\{[a-z]+\\\}`)

func (c call) matches(escapedPath string) bool {
	return regexp.MustCompile("^" + placeholder.ReplaceAllString(regexp.QuoteMeta(c.path), `[^/]+`) + "$").MatchString(escapedPath)
}

// fakeProxmox stands in for the API of one cluster. Its answers were written by hand from the published description.
type fakeProxmox struct {
	*httptest.Server
	t     *testing.T
	mu    sync.Mutex
	calls []string
	// data answers a path, without its query.
	data map[string]any
	// fail answers a path with a status.
	fail map[string]int
	// before runs ahead of each answer.
	before func(path string)
	token  string
	// posts are the changes made, and exit is how their tasks end.
	posts []string
	exit  string
	// toolRights is what the token for changes may do, by path.
	toolRights map[string]obj
	// afterPost puts a guest in the state a change leaves it in.
	afterPost func(call string, state obj)
}

func newFake(t *testing.T) *fakeProxmox {
	t.Helper()
	f := &fakeProxmox{t: t, fail: map[string]int{}, toolRights: map[string]obj{}, exit: "OK", token: "PVEAPIToken=root@pam!marmot=" + secret}
	f.data = map[string]any{
		"/access/permissions":                rights(auditor()),
		"/cluster/status":                    []obj{{"type": "node", "id": "node/pve", "name": "pve", "online": 1, "local": 1, "ip": "192.0.2.10"}},
		"/cluster/resources":                 []obj{{"type": "node", "id": "node/pve", "node": "pve", "status": "online"}},
		"/cluster/backup-info/not-backed-up": []obj{},
		"/storage":                           []obj{},
	}
	f.node("pve")
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	// Failed handshakes are part of the tests.
	f.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.StartTLS()
	t.Cleanup(f.Close)
	return f
}

// rights is what Proxmox answers for a role on /: it always lists these paths too.
func rights(role obj) obj {
	return obj{"/": role, "/access": role, "/access/groups": role, "/nodes": role, "/pool": role, "/sdn": role, "/storage": role, "/vms": role}
}

// auditor is what the role PVEAuditor holds.
func auditor() obj {
	return obj{"Datastore.Audit": 1, "Mapping.Audit": 1, "Pool.Audit": 1, "SDN.Audit": 1, "Sys.Audit": 1, "VM.Audit": 1, "VM.GuestAgent.Audit": 1}
}

func (f *fakeProxmox) node(name string) {
	base := "/nodes/" + name
	f.data[base+"/status"] = obj{
		"pveversion": "pve-manager/9.3.1/2d1a8e4b6f0c1a77", "uptime": 86400, "cpu": 0.0512, "loadavg": []string{"0.42", "0.30", "0.25"},
		"cpuinfo": obj{"model": "Intel(R) N100", "cpus": 4}, "memory": obj{"total": 16000000000, "used": 8000000000}, "rootfs": obj{"total": 100, "used": 40},
	}
	f.data[base+"/storage"] = []obj{}
	f.data[base+"/disks/list"] = []obj{}
	f.data[base+"/disks/zfs"] = []obj{}
	f.data[base+"/apt/update"] = []obj{}
	f.data[base+"/tasks"] = []obj{}
}

func (f *fakeProxmox) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json")
	f.calls = append(f.calls, path)
	if r.Method == http.MethodPost {
		f.change(w, r, path)
		return
	}
	i := slices.IndexFunc(allowed, func(c call) bool { return c.matches(path) })
	if r.Method != http.MethodGet || i < 0 {
		f.t.Errorf("the plugin made a call it may not: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	for key := range r.URL.Query() {
		if !slices.Contains(allowed[i].query, key) {
			f.t.Errorf("the plugin sent query key %q on %s", key, path)
		}
	}
	if f.before != nil {
		f.before(path)
	}
	signed := r.Header.Get("Authorization")
	own := strings.Contains(path, "/tasks/UPID") || r.URL.Query().Has("path")
	if own && signed == "PVEAPIToken="+toolsToken {
		if where := r.URL.Query().Get("path"); where != "" {
			_ = json.NewEncoder(w).Encode(obj{"data": f.toolRights[where]})
			return
		}
		_ = json.NewEncoder(w).Encode(obj{"data": obj{"status": "stopped", "exitstatus": f.exit, "user": canary, "upid": canary}})
		return
	}
	if signed != f.token || own {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if status, ok := f.fail[path]; ok {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(obj{"data": nil, "message": "it broke: " + canary})
		return
	}
	data, ok := f.data[path]
	if kind := r.URL.Query().Get("typefilter"); kind != "" {
		data = slices.DeleteFunc(slices.Clone(data.([]obj)), func(task obj) bool { return task["type"] != kind })
	}
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(obj{"data": data})
}

// change takes one of the three posts, with the token for changes only.
func (f *fakeProxmox) change(w http.ResponseWriter, r *http.Request, path string) {
	i := slices.IndexFunc(changes, func(c call) bool { return c.matches(path) })
	if i < 0 || r.URL.RawQuery != "" {
		f.t.Errorf("the plugin made a change it may not: %s", r.URL)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	_ = r.ParseForm()
	for key := range r.PostForm {
		if !slices.Contains(changes[i].query, key) {
			f.t.Errorf("the plugin sent %q with %s", key, path)
		}
	}
	if r.Header.Get("Authorization") != "PVEAPIToken="+toolsToken {
		f.t.Errorf("a change was sent with another token")
	}
	f.posts = append(f.posts, path)
	if status, ok := f.fail[path]; ok {
		w.WriteHeader(status)
		return
	}
	guest, call, _ := strings.Cut(path, "/status/")
	state := f.data[guest+"/status/current"].(obj)
	switch {
	case f.afterPost != nil:
		f.afterPost(call, state)
	case call == "shutdown":
		state["status"], state["uptime"] = "stopped", 0
	default:
		state["status"], state["uptime"] = "running", 0
	}
	for _, r := range f.data["/cluster/resources"].([]obj) {
		if id, ok := r["vmid"].(json.Number); ok && strings.HasSuffix(guest, "/"+id.String()) {
			r["status"] = state["status"]
		}
	}
	_ = json.NewEncoder(w).Encode(obj{"data": "UPID:pve1:0001:0002:6949:qm" + call + ":101:root@pam!marmot-tools:"})
}

func fingerprintOf(cert *x509.Certificate) string {
	return fmt.Sprintf("% X", sha256.Sum256(cert.Raw))
}

// config points a pipeline at the fake and trusts its certificate.
func (f *fakeProxmox) config(extra ...obj) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"host": f.URL, "token": secret, "certificate_fingerprint": fingerprintOf(f.Certificate())}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	return raw
}

// guest adds a guest: its entry in the resource list and its configuration.
func (f *fakeProxmox) guest(kind, node, id, name, status string, config obj, entry obj) {
	base := "/nodes/" + node + "/" + kind + "/" + id
	r := obj{"type": kind, "id": kind + "/" + id, "vmid": json.Number(id), "node": node, "name": name, "status": status, "template": 0, "maxmem": 2147483648}
	maps.Copy(r, entry)
	f.data["/cluster/resources"] = append(f.data["/cluster/resources"].([]obj), r)
	c := obj{
		// Each of these can hold a secret or a person's details.
		"description": "root password " + canary, "digest": canary, "searchdomain": canary, "hookscript": canary,
	}
	if kind == kindVM {
		maps.Copy(c, obj{"name": name, "ciuser": canary, "cipassword": canary, "sshkeys": canary, "cicustom": canary, "args": "-fw_cfg " + canary, "smbios1": canary, "ide2": "local-lvm:vm-" + id + "-cloudinit,media=cdrom"})
	} else {
		maps.Copy(c, obj{"hostname": name, "env": "TOKEN=" + canary, "entrypoint": "/bin/app --key " + canary, "lxc": [][]string{{"lxc.environment", canary}}})
	}
	maps.Copy(c, config)
	f.data[base+"/config"] = c
	f.data[base+"/status/current"] = obj{"status": status, "uptime": 3600, "ha": obj{"managed": 0}, "name": name}
	f.data[base+"/snapshot"] = []obj{{"name": "current", "description": "You are here!"}}
}

// home is a cluster of two nodes with a Docker machine, containers, two guests of one name, a template and its linked clone.
func home(t *testing.T) *fakeProxmox {
	f := newFake(t)
	f.node("pve1")
	f.node("pve2")
	f.data["/cluster/status"] = []obj{
		{"type": "cluster", "id": "cluster", "name": "home", "quorate": 1, "nodes": 2},
		{"type": "node", "id": "node/pve2", "name": "pve2", "online": 1},
		{"type": "node", "id": "node/pve1", "name": "pve1", "online": 1, "local": 1},
	}
	storage := func(node, name, kind, content string, shared, used, total int) obj {
		return obj{"type": "storage", "id": "storage/" + node + "/" + name, "node": node, "storage": name, "plugintype": kind, "content": content, "shared": shared, "status": "available", "disk": used, "maxdisk": total}
	}
	f.data["/cluster/resources"] = []obj{
		{"type": "node", "node": "pve1", "status": "online"}, {"type": "node", "node": "pve2", "status": "online"},
		{"type": "pool", "pool": "media"}, {"type": "sdn", "node": "pve1", "sdn": "localnetwork"},
		storage("pve2", "nas", "nfs", "iso,backup", 1, 900, 1000), storage("pve1", "nas", "nfs", "backup,iso", 1, 900, 1000),
		storage("pve1", "local-zfs", "zfspool", "rootdir,images", 0, 10, 100), storage("pve2", "local-zfs", "zfspool", "images,rootdir", 0, 20, 100),
	}
	f.data["/storage"] = []obj{
		{"storage": "nas", "type": "nfs", "server": "192.0.2.5", "export": "/mnt/tank/pve", "path": "/mnt/pve/nas", "options": canary, "username": canary, "password": canary},
		{"storage": "local-zfs", "type": "zfspool", "pool": "rpool/data"},
	}
	f.data["/cluster/backup-info/not-backed-up"] = []obj{{"vmid": 103, "name": "web", "type": "qemu"}, {"vmid": 105, "name": "test", "type": "qemu"}, {"vmid": 9000, "name": "debian", "type": "qemu"}}

	f.guest(kindVM, "pve1", "101", "docker", "running", obj{
		"cores": 2, "sockets": 2, "memory": "4096", "ostype": "l26", "onboot": 1, "agent": "enabled=1,fstrim_cloned_disks=1",
		"scsi0": "local-zfs:vm-101-disk-0,iothread=1,size=32G", "scsi10": "local-zfs:vm-101-disk-2,size=1T", "scsi2": "/dev/disk/by-id/ata-WDC=1,size=4T,serial=" + canary,
		"net0": "virtio=BC:24:11:00:00:01,bridge=vmbr0",
	}, obj{"tags": "media;docker", "pool": "media", "hastate": "started", "cpu": 0.25, "mem": 1073741824, "uptime": 3600})
	f.data["/nodes/pve1/qemu/101/agent/get-host-name"] = obj{"result": obj{"host-name": "Media.home.example"}}
	f.data["/nodes/pve1/qemu/101/agent/network-get-interfaces"] = obj{"result": []obj{
		{"name": "lo", "hardware-address": "00:00:00:00:00:00", "ip-addresses": []obj{{"ip-address": "127.0.0.1", "ip-address-type": "ipv4"}}},
		{"name": "eth0", "hardware-address": "bc:24:11:00:00:01", "ip-addresses": []obj{{"ip-address": "192.0.2.21"}, {"ip-address": "2001:db8::21"}, {"ip-address": "fe80::1"}}},
		{"name": "docker0", "hardware-address": "02:42:00:00:00:01", "ip-addresses": []obj{{"ip-address": "172.17.0.1"}}},
	}}
	f.data["/nodes/pve1/qemu/101/snapshot"] = []obj{
		{"name": "before-update", "snaptime": 1766000000, "vmstate": 1, "description": canary}, {"name": "current", "description": canary, "parent": "before-update"},
	}

	f.guest(kindCT, "pve1", "102", "dns.home.example", "running", obj{
		"memory": 512, "ostype": "debian", "unprivileged": 1, "rootfs": "local-zfs:subvol-102-disk-0,size=8G", "mp0": "/tank/media,mp=/media,ro=1",
		"net0": "name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:02,ip=dhcp",
	}, nil)
	f.data["/nodes/pve1/lxc/102/interfaces"] = []obj{{"name": "eth0", "hwaddr": "bc:24:11:00:00:02", "hardware-address": "bc:24:11:00:00:02", "ip-addresses": []obj{{"ip-address": "192.0.2.22", "ip-address-type": "inet"}}}}

	f.guest(kindVM, "pve2", "103", "web", "running", obj{"scsi0": "local-zfs:vm-103-disk-0,size=10G"}, nil)
	f.guest(kindCT, "pve2", "104", "web", "stopped", obj{"cores": 1, "rootfs": "local-zfs:subvol-104-disk-0,size=4G"}, nil)
	f.guest(kindVM, "pve2", "9000", "debian", "stopped", obj{"template": 1, "agent": "1", "scsi0": "local-zfs:base-9000-disk-0,size=10G"}, obj{"template": 1})
	f.guest(kindVM, "pve2", "105", "test", "stopped", obj{"agent": "1", "onboot": 1, "scsi0": "local-zfs:base-9000-disk-0/vm-105-disk-0,size=10G"}, nil)
	return f
}
