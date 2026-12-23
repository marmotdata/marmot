package truenas

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

type obj = map[string]any

const (
	// canary stands in every field of the fake that can hold a secret or free text.
	canary  = "MARMOT_CANARY"
	testKey = "1-MARMOTKEYabcdefghijklmnopqrstuvwxyz"
)

// fake is a TrueNAS that knows only the calls the plugin may make, and fails the test on any other. It follows the public API reference by hand.
type fake struct {
	*httptest.Server
	t     *testing.T
	mu    sync.Mutex
	items map[string][]obj
	// answers are the results of the calls that are no query, and refuse the error name of calls that fail.
	answers map[string]any
	refuse  map[string]string
	login   any
	// whole ignores the select option, as a version that doesn't know a field might.
	whole bool
	// nothing is a call answered with null.
	nothing string
	// leftover is a dataset TrueNAS keeps for itself, which it counts snapshots of and lists nowhere.
	leftover string
	calls    []string
	signIns  int
}

func date(text string) obj {
	var t instant
	if err := json.Unmarshal([]byte(`"`+text+`"`), &t); err != nil || t.IsZero() {
		panic(text)
	}
	return obj{"$date": t.UnixMilli()}
}

func prop(raw string) obj {
	return obj{"parsed": raw, "rawvalue": raw, "value": raw, "source": "LOCAL"}
}

func zfs(id, kind, mount string, used, own, snaps, below string) obj {
	pool, _, _ := strings.Cut(id, "/")
	d := obj{
		"id": id, "name": id, "type": kind, "pool": pool, "mountpoint": mount, "encrypted": false, "locked": false, "comments": prop(canary), "user_properties": obj{"x": prop(canary)},
		"used": prop(used), "usedbydataset": prop(own), "usedbysnapshots": prop(snaps), "usedbychildren": prop(below), "available": prop("4000"), "quota": prop("0"), "refquota": prop("0"), "readonly": prop("off"),
		"children": []obj{{"id": canary}},
	}
	if mount == "" {
		d["mountpoint"] = nil
	}
	return d
}

func diskOf(name, serial, pool string) obj {
	return obj{"identifier": "{serial}" + serial, "name": name, "serial": serial, "model": "WDC WD40", "type": "HDD", "size": 4000787030016, "rotationrate": 5400, "bus": "ATA", "pool": pool, "description": canary, "passwd": canary}
}

func member(name, status string, checksum int) obj {
	return obj{"type": "DISK", "disk": name, "status": status, "path": "/dev/disk/by-partuuid/" + name, "stats": obj{"read_errors": 0, "write_errors": 0, "checksum_errors": checksum}, "children": []obj{}}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, refuse: map[string]string{}}
	f.login = obj{"response_type": "SUCCESS", "authenticator": "LEVEL_1", "user_info": obj{"pw_name": "marmot", "attributes": obj{"note": canary}, "privilege": obj{"roles": obj{"$set": []string{"READONLY_ADMIN", "POOL_READ"}}, "web_shell": false}}}
	cron := obj{"minute": "0", "hour": "3", "dom": "*", "month": "*", "dow": "*", "begin": "00:00", "end": "23:59"}
	f.items = map[string][]obj{
		"pool.query": {
			{"id": 1, "name": "tank", "guid": canary, "status": "ONLINE", "healthy": true, "warning": false, "status_detail": canary, "path": "/mnt/tank", "size": 8000, "allocated": 6000, "free": 2000,
				"scan":     obj{"function": "SCRUB", "state": "FINISHED", "start_time": date("2026-12-07T00:00:00Z"), "end_time": date("2026-12-07T09:30:00Z"), "errors": 0, "percentage": 100.0},
				"topology": obj{"data": []obj{{"type": "RAIDZ1", "status": "ONLINE", "disk": nil, "children": []obj{member("sda", "ONLINE", 0), member("sdb", "ONLINE", 2), member("sdc", "ONLINE", 0)}}}, "cache": []obj{}, "log": []obj{}, "spare": []obj{}, "special": []obj{}, "dedup": []obj{}}},
			{"id": 2, "name": "fast", "guid": canary, "status": "DEGRADED", "healthy": false, "warning": true, "status_detail": canary, "path": "/mnt/fast", "size": 1000, "allocated": 100, "free": 900, "scan": nil,
				"topology": obj{"data": []obj{{"type": "MIRROR", "status": "DEGRADED", "children": []obj{member("nvme0n1", "ONLINE", 0), member("nvme1n1", "FAULTED", 9)}}}}},
		},
		"pool.dataset.query": {
			zfs("tank", "FILESYSTEM", "/mnt/tank", "6000", "1", "0", "5999"),
			zfs("tank/media", "FILESYSTEM", "/mnt/tank/media", "4000", "3000", "1000", "0"),
			zfs("tank/Photo Album", "FILESYSTEM", "/mnt/tank/Photo Album", "900", "900", "0", "0"),
			zfs("tank/vm", "FILESYSTEM", "/mnt/tank/vm", "500", "0", "0", "500"),
			zfs("tank/vm/home assistant", "VOLUME", "", "500", "500", "0", "0"),
			zfs("tank/.system", "FILESYSTEM", "", "1", "1", "0", "0"),
			zfs("tank/ix-apps/docker", "FILESYSTEM", "/mnt/.ix-apps/docker", "1", "1", "0", "0"),
			zfs("fast", "FILESYSTEM", "/mnt/fast", "100", "0", "0", "100"),
			zfs("fast/backup", "FILESYSTEM", "/mnt/fast/backup", "100", "100", "0", "0"),
			zfs("boot-pool/ROOT", "FILESYSTEM", "", "1", "1", "0", "0"),
		},
		"pool.snapshottask.query": {
			{"id": 1, "dataset": "tank/media", "recursive": true, "exclude": []string{}, "enabled": true, "lifetime_value": 2, "lifetime_unit": "WEEK", "naming_schema": canary, "schedule": cron, "state": obj{"state": "FINISHED"}},
			{"id": 2, "dataset": "tank", "recursive": true, "exclude": []string{"tank/vm", "tank/media", "tank/Photo*"}, "enabled": true, "lifetime_value": 1, "lifetime_unit": "DAY", "schedule": cron},
			{"id": 3, "dataset": "tank/Photo Album", "recursive": false, "exclude": []string{}, "enabled": false, "lifetime_value": 1, "lifetime_unit": "DAY", "schedule": cron},
		},
		"replication.query": {
			{"id": 1, "name": "media to fast", "direction": "PUSH", "transport": "LOCAL", "source_datasets": []string{"tank/media"}, "target_dataset": "fast/backup", "recursive": true, "exclude": []string{}, "enabled": true, "encryption_key": canary, "ssh_credentials": obj{"attributes": obj{"private_key": canary}}, "state": obj{"state": "ERROR", "error": canary}},
		},
		"disk.query": {diskOf("sda", "WD-1", "tank"), diskOf("sdb", "WD-2", "tank"), diskOf("sdc", "WD-3", "tank"), diskOf("nvme0n1", "NV-1", "fast"), diskOf("nvme1n1", "NV-2", "fast"), {"identifier": "{devicename}sdd", "name": "sdd", "serial": "", "model": "Virtual", "type": "HDD", "size": 5, "rotationrate": nil, "bus": "SCSI", "pool": nil, "description": canary}},
		"service.query": {
			{"id": 4, "service": "cifs", "state": "RUNNING", "enable": true, "pids": []int{1}}, {"id": 9, "service": "nfs", "state": "STOPPED", "enable": false, "pids": []int{}}, {"id": 5, "service": "ssh", "state": "RUNNING"},
		},
		"sharing.smb.query": {
			{"id": 1, "name": "Media", "path": "/mnt/tank/media", "enabled": true, "readonly": false, "purpose": "DEFAULT_SHARE", "comment": canary, "options": obj{"x": canary}},
		},
		"sharing.nfs.query": {
			{"id": 1, "path": "/mnt/tank/media/films", "enabled": true, "ro": true, "networks": []string{"192.0.2.0/24"}, "hosts": []string{}, "comment": canary},
			{"id": 2, "path": "/mnt/tank/media/films", "enabled": true, "ro": true, "networks": []string{}, "hosts": []string{"desk.lan"}, "comment": canary},
			{"id": 3, "path": "/mnt/tank/media/films", "enabled": false, "ro": false, "networks": []string{}, "hosts": []string{}, "comment": canary},
		},
		"app.query": {
			{"id": "jellyfin", "name": "jellyfin", "state": "RUNNING", "version": "1.2.0", "human_version": "10.11.1_1.2.0", "latest_version": "1.3.0", "upgrade_available": true, "image_updates_available": false, "custom_app": false, "notes": canary, "config": obj{"password": canary}, "portals": obj{"Web UI": canary},
				"active_workloads": obj{
					"containers": 1, "used_ports": []obj{{"container_port": 8096, "protocol": "tcp", "host_ports": []obj{{"host_port": 30013, "host_ip": "0.0.0.0"}, {"host_port": 30013, "host_ip": "::"}}}},
					"container_details": []obj{{"id": canary, "service_name": "jellyfin", "image": "jellyfin/jellyfin:10.11.1", "state": "running", "volume_mounts": []obj{{"source": canary}}}},
					"volumes":           []obj{{"source": "/mnt/tank/media", "destination": "/media", "mode": "ro", "type": "bind"}, {"source": "/mnt/.ix-apps/app_mounts/jellyfin/config", "destination": "/config", "mode": "rw", "type": "bind"}, {"source": "/etc/localtime", "destination": "/etc/localtime", "type": "bind"}},
					"networks":          []obj{{"Labels": obj{"x": canary}}},
				}},
			{"id": "old", "name": "old", "state": "CRASHED", "version": "2.0.0", "human_version": "", "latest_version": nil, "upgrade_available": false, "image_updates_available": false, "custom_app": true, "active_workloads": obj{"containers": 0, "used_ports": []obj{}, "container_details": []obj{}, "volumes": []obj{}}},
		},
		"vm.query": {
			{"id": 1, "name": "home", "description": canary, "command_line_args": canary, "vcpus": 1, "cores": 2, "threads": 2, "memory": 4096, "autostart": true, "status": obj{"state": "RUNNING", "pid": 4, "domain_state": canary},
				"devices": []obj{{"id": 1, "attributes": obj{"dtype": "DISK", "path": "/dev/zvol/tank/vm/home+assistant"}}, {"id": 2, "attributes": obj{"dtype": "DISPLAY", "password": canary}}, {"id": 3, "attributes": obj{"dtype": "NIC", "mac": canary}}}},
		},
		"container.query": {
			{"id": 1, "uuid": canary, "name": "pihole", "description": canary, "initenv": obj{"PASSWORD": canary}, "memory": nil, "autostart": true, "dataset": "fast/.truenas_containers/containers/pihole", "status": obj{"state": "STOPPED", "pid": nil},
				"devices": []obj{{"id": 1, "attributes": obj{"dtype": "FILESYSTEM", "source": "/mnt/tank/media/lists", "target": canary}}}},
		},
	}
	f.answers = map[string]any{
		"system.info":                 obj{"version": "27.0.1", "hostname": "NAS.lan", "physmem": 34359738368, "model": "Intel N100", "system_product": "TERRAMASTER", "system_serial": canary, "ecc_memory": true, "license": obj{"key": canary}},
		"interface.ip_in_use":         []obj{{"type": "INET", "address": "192.0.2.10", "netmask": 24, "broadcast": "192.0.2.255"}},
		"docker.status":               obj{"status": "RUNNING", "description": canary},
		"docker.config":               obj{"id": 1, "pool": "fast", "secure_registry_mirrors": []string{canary}},
		"disk.temperatures":           obj{"sda": 31, "sdb": 33.5, "sdc": nil},
		"pool.dataset.snapshot_count": 14,
		"alert.list": []obj{
			{"id": "1", "klass": "ScrubPaused", "level": "WARNING", "text": "raw %(pool)s", "formatted": "Scrub of <b>tank</b> is paused &amp; waits", "datetime": date("2026-12-20T10:00:00Z"), "dismissed": false, "args": obj{"x": canary}, "mail": obj{"to": canary}, "key": canary, "node": canary},
			{"id": "2", "klass": "VolumeStatus", "level": "CRITICAL", "text": "Pool fast state is DEGRADED", "formatted": nil, "datetime": date("2026-12-22T10:00:00Z"), "dismissed": false},
			{"id": "3", "klass": "Old", "level": "ERROR", "text": canary, "datetime": date("2026-12-01T10:00:00Z"), "dismissed": true},
			{"id": "4", "klass": "Note", "level": "INFO", "text": canary, "datetime": date("2026-12-01T10:00:00Z"), "dismissed": false},
		},
	}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// extras are the query options besides select that the plugin sends.
var extras = map[string]obj{
	"pool.dataset.query": {"flat": true, "retrieve_user_props": false, "properties": []any{"used", "available", "quota", "refquota", "volsize", "usedbydataset", "usedbysnapshots", "usedbychildren", "readonly", "mountpoint", "encryption", "keystatus"}},
	"disk.query":         {"pools": true},
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/current" {
		f.t.Errorf("the plugin opened %s", r.URL.Path)
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	signedIn := false
	for {
		var call struct {
			Version string `json:"jsonrpc"`
			ID      any    `json:"id"`
			Method  string `json:"method"`
			Params  []any  `json:"params"`
		}
		if conn.ReadJSON(&call) != nil {
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, call.Method)
		result, refused := f.answer(call.Method, call.Params, &signedIn)
		f.mu.Unlock()
		_ = conn.WriteJSON(obj{"jsonrpc": "2.0", "method": "collection_update", "params": obj{"collection": canary}})
		reply := obj{"jsonrpc": "2.0", "id": call.ID}
		switch refused {
		case "":
			reply["result"] = result
		case "ENOMETHOD":
			reply["error"] = obj{"code": -32601, "message": "Method does not exist", "data": nil}
		default:
			reply["error"] = obj{"code": -32001, "message": "Method call error", "data": obj{"error": 13, "errname": refused, "reason": canary, "trace": obj{"formatted": canary}}}
		}
		if conn.WriteJSON(reply) != nil {
			return
		}
	}
}

func (f *fake) answer(method string, params []any, signedIn *bool) (any, string) {
	if name := f.refuse[method]; name != "" {
		return nil, name
	}
	if method == "auth.login_ex" {
		f.signIns++
		want := []any{obj{"mechanism": "API_KEY_PLAIN", "username": "marmot", "api_key": testKey}}
		if !reflect.DeepEqual(params, want) {
			return obj{"response_type": "AUTH_ERR"}, ""
		}
		*signedIn = true
		return f.login, ""
	}
	if !*signedIn {
		return nil, "ENOTAUTHENTICATED"
	}
	if method == f.nothing {
		return nil, ""
	}
	if items, ok := f.items[method]; ok {
		options, _ := params[1].(obj)
		extra, _ := options["extra"].(obj)
		if len(params) != 2 || !reflect.DeepEqual(extra, extras[method]) || len(options) > 2 {
			f.t.Errorf("the plugin called %s with %v", method, params)
		}
		out := []obj{}
		for _, item := range items {
			if !f.whole {
				picked := obj{}
				for _, field := range options["select"].([]any) {
					if v, ok := item[field.(string)]; ok {
						picked[field.(string)] = v
					}
				}
				item = picked
			}
			out = append(out, item)
		}
		return out, ""
	}
	if method == "pool.dataset.snapshot_count" && len(params) == 1 && strings.HasSuffix(fmt.Sprint(params[0]), "/ix-apps") && params[0] != f.leftover {
		return nil, "EINVAL"
	}
	if method == "zfs.resource.query" {
		for _, pool := range []string{"tank", "fast"} {
			if reflect.DeepEqual(params, []any{obj{"paths": []any{pool + "/ix-apps"}, "properties": nil}}) {
				if pool+"/ix-apps" == f.leftover {
					return []obj{{"name": f.leftover, "type": "FILESYSTEM", "pool": pool, "properties": nil}}, ""
				}
				return []obj{}, ""
			}
		}
	}
	want := map[string]int{"interface.ip_in_use": 1, "disk.temperatures": 1, "pool.dataset.snapshot_count": 1}[method]
	answer, ok := f.answers[method]
	if !ok || len(params) != want {
		f.t.Errorf("the plugin called %s with %v, which it may not", method, params)
	}
	return answer, ""
}

func (f *fake) edit(method, name string, changes obj) {
	i := slices.IndexFunc(f.items[method], func(o obj) bool { return o["name"] == name || o["id"] == name })
	require.GreaterOrEqual(f.t, i, 0, "%s has no %s", method, name)
	for k, v := range changes {
		f.items[method][i][k] = v
	}
}

func (f *fake) config(more ...obj) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"host": f.URL, "api_key": testKey, "certificate_fingerprint": fingerprintOf(f.Certificate())}
	for _, m := range more {
		for k, v := range m {
			c[k] = v
		}
	}
	return c
}

func fingerprintOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	text, err := pluginsdk.ParseFingerprint(hex.EncodeToString(sum[:]))
	if err != nil {
		panic(err)
	}
	return text
}

type found struct {
	// notRead has a line for each part: where it is, its type and the reason.
	notRead []string
	assets  map[string]pluginsdk.Asset
	edges   []string
	stats   map[string]float64
}

func run(t *testing.T, f *fake, more ...obj) (found, error) {
	t.Helper()
	raw := f.config(more...)
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err)
	res, err := (&Source{}).Discover(context.Background(), raw)
	if err != nil {
		require.NotContains(t, err.Error(), canary)
		require.NotContains(t, err.Error(), "MARMOTKEY")
		return found{}, err
	}
	all, err := json.Marshal(res)
	require.NoError(t, err)
	require.NotContains(t, string(all), canary)
	require.NotContains(t, string(all), "MARMOTKEY")
	out := found{assets: map[string]pluginsdk.Asset{}, stats: map[string]float64{}}
	short := func(mrn string) string { return strings.TrimPrefix(mrn, "mrn://asset/") }
	for _, a := range res.Assets {
		require.NotContains(t, out.assets, short(*a.MRN), "sent twice")
		out.assets[short(*a.MRN)] = a
	}
	for _, e := range res.Lineage {
		out.edges = append(out.edges, fmt.Sprintf("%s %s %s", short(e.Source), e.Type, short(e.Target)))
	}
	for _, p := range res.NotRead {
		out.notRead = append(out.notRead, strings.TrimSpace(short(p.Under)+" "+p.Type)+": "+p.Reason)
	}
	for _, s := range res.Statistics {
		out.stats[short(s.AssetMRN)+" "+s.MetricName] = s.Value
	}
	slices.Sort(out.edges)
	return out, nil
}
