package truenas

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscover(t *testing.T) {
	for name, whole := range map[string]bool{"fields as asked": false, "every field sent": true} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.whole = whole
			got, err := run(t, f)
			require.NoError(t, err)
			assert.Equal(t, 1, f.signIns, "a run signs in once")
			assert.Equal(t, []string{
				"app/truenas/nas.jellyfin", "app/truenas/nas.old",
				"dataset/truenas/nas.fast.backup", "dataset/truenas/nas.tank.media", "dataset/truenas/nas.tank.photo-album", "dataset/truenas/nas.tank.vm", "dataset/truenas/nas.tank.vm.home-assistant",
				"disk/truenas/nas.nv-1", "disk/truenas/nas.nv-2", "disk/truenas/nas.sdd", "disk/truenas/nas.wd-1", "disk/truenas/nas.wd-2", "disk/truenas/nas.wd-3",
				"lxc-container/truenas/nas.pihole", "pool/truenas/nas.fast", "pool/truenas/nas.tank",
				"share/truenas/nas.nfs.mnt.tank.media.films", "share/truenas/nas.smb.media", "system/truenas/nas", "virtual-machine/truenas/nas.home",
			}, slices.Sorted(maps.Keys(got.assets)))

			meta := func(mrn string) map[string]any { return got.assets[mrn].Metadata }
			assert.Equal(t, map[string]any{"version": "27.0.1", "hostname": "nas", "addresses": []any{"192.0.2.10"}, "hardware": "TERRAMASTER", "cpu_model": "Intel N100", "memory_bytes": 34359738368.0, "ecc_memory": true}, meta("system/truenas/nas"))
			assert.Equal(t, map[string]any{"status": "ONLINE", "healthy": true, "layout": "RAIDZ1 of 3 disks", "last_scan": "scrub finished on 2026-12-07 with 0 errors", "path": "/mnt/tank"}, meta("pool/truenas/nas.tank"))
			assert.Equal(t, map[string]any{"dataset_type": "FILESYSTEM", "path": "/mnt/tank/media", "snapshot_schedules": []any{"every day at 03:00, kept for 2 weeks"}, "replicated_to": []any{"fast/backup"}, "encrypted": false, "locked": false, "read_only": false}, meta("dataset/truenas/nas.tank.media"))
			assert.NotContains(t, meta("dataset/truenas/nas.tank.photo-album"), "snapshot_schedules", "one task leaves it out and the other is off")
			assert.Equal(t, []any{"tank/media"}, meta("dataset/truenas/nas.fast.backup")["replicated_from"])
			assert.Equal(t, map[string]any{"protocol": "NFS", "path": "/mnt/tank/media/films", "enabled": true, "reachable": false, "read_only": true, "allowed_clients": []any{"192.0.2.0/24", "desk.lan"}}, meta("share/truenas/nas.nfs.mnt.tank.media.films"))
			assert.Equal(t, true, meta("share/truenas/nas.smb.media")["reachable"])
			assert.Equal(t, map[string]any{"state": "RUNNING", "version": "1.2.0", "software_version": "10.11.1_1.2.0", "upgrade_available": true, "image_updates_available": false, "custom_app": false, "images": []any{"jellyfin/jellyfin:10.11.1"}, "listens": []any{"30013/tcp"}, "paths": []any{"/mnt/.ix-apps/app_mounts/jellyfin/config", "/mnt/tank/media"}}, meta("app/truenas/nas.jellyfin"))
			assert.Equal(t, map[string]any{"state": "RUNNING", "start_at_boot": true, "cpus": 4.0, "memory_mib": 4096.0, "paths": []any{"/dev/zvol/tank/vm/home+assistant"}}, meta("virtual-machine/truenas/nas.home"))

			has := func(edge string) { t.Helper(); assert.Contains(t, got.edges, edge) }
			has("system/truenas/nas CONTAINS pool/truenas/nas.tank")
			has("pool/truenas/nas.tank CONTAINS dataset/truenas/nas.tank.media")
			has("dataset/truenas/nas.tank.vm CONTAINS dataset/truenas/nas.tank.vm.home-assistant")
			has("disk/truenas/nas.wd-1 DEPENDS_ON pool/truenas/nas.tank")
			has("dataset/truenas/nas.tank.media DEPENDS_ON share/truenas/nas.smb.media")
			has("dataset/truenas/nas.tank.media DEPENDS_ON share/truenas/nas.nfs.mnt.tank.media.films")
			has("dataset/truenas/nas.tank.media DEPENDS_ON app/truenas/nas.jellyfin")
			has("pool/truenas/nas.fast DEPENDS_ON app/truenas/nas.jellyfin")
			has("pool/truenas/nas.fast DEPENDS_ON app/truenas/nas.old")
			has("dataset/truenas/nas.tank.vm.home-assistant DEPENDS_ON virtual-machine/truenas/nas.home")
			has("pool/truenas/nas.fast DEPENDS_ON lxc-container/truenas/nas.pihole")
			has("dataset/truenas/nas.tank.media DEPENDS_ON lxc-container/truenas/nas.pihole")
			has("app/truenas/nas.jellyfin CONTAINS compose-project/docker/\"nas.lan\".ix-jellyfin")
			assert.Len(t, got.edges, 34, "14 below the server, 5 below pools, 5 from disks, 8 to what uses data and 2 to compose projects")
			assert.Equal(t, 4000.0, got.stats["dataset/truenas/nas.tank.media used_bytes"])
			assert.Equal(t, 1000.0, got.stats["dataset/truenas/nas.tank.media snapshot_bytes"])
			assert.Equal(t, 8000.0, got.stats["pool/truenas/nas.tank total_bytes"])

			again, err := run(t, f)
			require.NoError(t, err)
			assert.Equal(t, got, again)
		})
	}
}

func TestNamesThatDifferInCase(t *testing.T) {
	f := newFake(t)
	f.items["pool.dataset.query"] = append(f.items["pool.dataset.query"], zfs("tank/Media", "FILESYSTEM", "/mnt/tank/Media", "7", "7", "0", "0"))
	got, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, "tank/media", *got.assets["dataset/truenas/nas.tank.media"].Name, "the one that was there keeps its name")
	assert.Contains(t, got.edges, "dataset/truenas/nas.tank.media DEPENDS_ON share/truenas/nas.smb.media")
	n := 0
	for mrn, a := range got.assets {
		if strings.HasPrefix(mrn, "dataset/truenas/nas.tank.media~") {
			n++
			assert.Equal(t, "tank/Media", *a.Name)
		}
	}
	assert.Equal(t, 1, n)
}

// What can't be read must never look like something that was removed.
func TestPartsNotRead(t *testing.T) {
	types := map[string]string{"the pools": typePool, "the datasets": typeDataset, "the disks": typeDisk, "the shares": typeShare, "the apps": typeApp, "the virtual machines": typeVM, "the LXC containers": typeContainer}
	for method, says := range map[string]string{
		"pool.query": "the pools", "pool.dataset.query": "the datasets", "pool.snapshottask.query": "the datasets", "replication.query": "the datasets", "disk.query": "the disks",
		"service.query": "the shares", "sharing.smb.query": "the shares", "sharing.nfs.query": "the shares", "docker.status": "the apps", "docker.config": "the apps", "app.query": "the apps", "vm.query": "the virtual machines", "container.query": "the LXC containers",
	} {
		t.Run(method, func(t *testing.T) {
			f := newFake(t)
			f.refuse[method] = "EACCES"
			got, err := run(t, f)
			require.NoError(t, err)
			reason := ": Marmot can't read " + says + ", because its API key may not. Give the user marmot the role Readonly Admin."
			want := []string{types[says] + reason}
			if types[says] == typeDataset {
				want = append(want, "pool/truenas/nas.fast"+reason, "pool/truenas/nas.tank"+reason)
			}
			assert.Equal(t, want, got.notRead)
			for mrn, a := range got.assets {
				assert.NotEqual(t, types[says], a.Type, "%s counts as read when it is sent", mrn)
			}
			f.refuse[method] = "EFAULT"
			_, err = run(t, f)
			require.ErrorContains(t, err, "TrueNAS could not answer "+method+" (EFAULT)")
		})
	}
	t.Run("two parts", func(t *testing.T) {
		f := newFake(t)
		f.refuse["disk.query"], f.refuse["vm.query"] = "EACCES", "EACCES"
		got, err := run(t, f)
		require.NoError(t, err)
		require.Len(t, got.notRead, 2)
		assert.Contains(t, got.notRead[0], "the disks")
		assert.Contains(t, got.notRead[1], "the virtual machines")
	})
	t.Run("a null list", func(t *testing.T) {
		f := newFake(t)
		f.nothing = "vm.query"
		_, err := run(t, f)
		require.EqualError(t, err, "TrueNAS answered vm.query without any data")
	})
	t.Run("offline pool", func(t *testing.T) {
		f := newFake(t)
		f.edit("pool.query", "fast", obj{"status": "OFFLINE", "topology": nil, "size": nil, "allocated": nil, "free": nil})
		f.items["pool.dataset.query"] = f.items["pool.dataset.query"][:6]
		f.items["sharing.smb.query"] = append(f.items["sharing.smb.query"], obj{"name": "Backup", "path": "/mnt/fast/backup", "enabled": true}, obj{"name": "Fast", "path": "/mnt/fast", "enabled": true})
		got, err := run(t, f)
		require.NoError(t, err)
		assert.Equal(t, []string{"pool/truenas/nas.fast: Marmot can't read the datasets of the pool fast, because the pool is offline."}, got.notRead)
		assert.Contains(t, got.assets, "pool/truenas/nas.fast")
		assert.Contains(t, got.assets, "dataset/truenas/nas.tank.media")
		assert.Equal(t, false, got.assets["share/truenas/nas.smb.backup"].Metadata["reachable"])
		assert.NotContains(t, got.edges, "pool/truenas/nas.fast DEPENDS_ON share/truenas/nas.smb.backup", "its dataset is only out of sight")
		assert.Contains(t, got.edges, "pool/truenas/nas.fast DEPENDS_ON share/truenas/nas.smb.fast")
	})
	for _, state := range []string{"PENDING", "STOPPED", "INITIALIZING", "STOPPING", "FAILED", "MIGRATING", "MIGRATION_FAILED"} {
		t.Run("apps "+state, func(t *testing.T) {
			f := newFake(t)
			f.answers["docker.status"] = obj{"status": state}
			f.items["app.query"] = nil
			got, err := run(t, f)
			require.NoError(t, err)
			assert.Equal(t, []string{"App: Marmot can't read the apps, because the apps service of TrueNAS isn't running."}, got.notRead)
		})
	}
	t.Run("apps never set up", func(t *testing.T) {
		f := newFake(t)
		f.answers["docker.status"] = obj{"status": "UNCONFIGURED"}
		got, err := run(t, f)
		require.NoError(t, err)
		assert.NotContains(t, f.calls, "app.query")
		assert.NotContains(t, got.assets, "app/truenas/nas.jellyfin")
		assert.Empty(t, got.notRead)
	})
	t.Run("before TrueNAS 27", func(t *testing.T) {
		f := newFake(t)
		f.refuse["container.query"] = "ENOMETHOD"
		got, err := run(t, f)
		require.NoError(t, err)
		assert.NotContains(t, got.assets, "lxc-container/truenas/nas.pihole")
		assert.Empty(t, got.notRead)
	})
}

func TestSignIn(t *testing.T) {
	for kind, says := range map[string]string{
		"AUTH_ERR": "doesn't accept this API key for the user marmot", "EXPIRED": "has expired", "DENIED": "no access to TrueNAS", "REDIRECT": "on standby", "OTP_REQUIRED": "one-time password", "NEW": "doesn't speak as TrueNAS does",
	} {
		f := newFake(t)
		f.login = obj{"response_type": kind, "username": canary}
		_, err := run(t, f)
		require.ErrorContains(t, err, says)
	}
	f := newFake(t)
	f.refuse["auth.login_ex"] = "ENOMETHOD"
	_, err := run(t, f)
	require.ErrorContains(t, err, "Marmot needs TrueNAS 25.04 or later")

	f = newFake(t)
	_, err = run(t, f, obj{"username": "root"})
	require.ErrorContains(t, err, "for the user root")

	for _, role := range []string{"FULL_ADMIN", "SHARING_SMB_WRITE", "SNAPSHOT_DELETE"} {
		f = newFake(t)
		f.login = obj{"response_type": "SUCCESS", "user_info": obj{"privilege": obj{"roles": []string{"READONLY_ADMIN", role}}}}
		got, err := run(t, f)
		require.NoError(t, err)
		assert.Contains(t, got.assets["system/truenas/nas"].Metadata["credential_warning"], "can change your TrueNAS")
	}
}

func TestCertificate(t *testing.T) {
	f := newFake(t)
	_, err := run(t, f, obj{"certificate_fingerprint": ""})
	require.ErrorContains(t, err, fingerprintOf(f.Certificate()))
	require.ErrorContains(t, err, "your browser shows")
	var untrusted *pluginsdk.CertificateError
	require.ErrorAs(t, err, &untrusted, "Marmot offers to trust the fingerprint in it")
	assert.False(t, untrusted.Changed)
	_, err = run(t, f, obj{"certificate_fingerprint": strings.Repeat("ab", 32)})
	require.ErrorContains(t, err, "not the one you trusted")
	assert.Empty(t, f.calls, "nothing is sent before the certificate is trusted")
	_, err = run(t, f, obj{"certificate_fingerprint": "sha256 Fingerprint=" + strings.ToLower(fingerprintOf(f.Certificate()))})
	require.NoError(t, err)

	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	_, err = (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": other.URL, "api_key": testKey, "certificate_fingerprint": fingerprintOf(other.Certificate())})
	require.ErrorContains(t, err, "this is TrueNAS 25.04 or later")
	gone := newFake(t)
	gone.Close()
	_, err = run(t, gone)
	require.ErrorContains(t, err, "cannot reach TrueNAS at 127.0.0.1")
}

func TestHost(t *testing.T) {
	for text, want := range map[string]string{
		"truenas.local": "truenas.local:443", "http://truenas.local": "truenas.local:443", "http://192.0.2.1:80/ui/": "192.0.2.1:443", "https://nas.lan:8443/ui/dashboard?x#y": "nas.lan:8443",
		"192.0.2.1": "192.0.2.1:443", "nas:444": "nas:444", "https://[2001:db8::1]": "[2001:db8::1]:443", "wss://nas/api/current": "nas:443",
	} {
		got, err := parseHost(text)
		require.NoError(t, err, text)
		assert.Equal(t, want, got)
	}
	for text, says := range map[string]string{
		"http://nas:8080": "without encryption", "https://root:hunter2@nas": "leave the user and password out", "ssh://nas": "must look like", "https://": "must look like",
	} {
		_, err := parseHost(text)
		require.ErrorContains(t, err, says)
		assert.NotContains(t, err.Error(), "hunter2")
	}
}

func TestSchedule(t *testing.T) {
	for want, s := range map[string]schedule{
		"every hour":                         {"00", "*", "*", "*", "*", "00:00", "23:59"},
		"every day at 03:05":                 {"5", "3", "*", "*", "*", "00:00", "23:59"},
		"every Sunday at 00:00":              {"0", "0", "*", "*", "7", "00:00", "23:59"},
		"every Monday at 00:00":              {"0", "0", "*", "*", "mon", "00:00", "23:59"},
		"on day 1 of every month at 12:30":   {"30", "12", "1", "*", "*", "00:00", "23:59"},
		"at the cron times */15 * * * *":     {"*/15", "*", "*", "*", "*", "00:00", "23:59"},
		"at the cron times 0 0 * * 1-5":      {"0", "0", "*", "*", "1-5", "00:00", "23:59"},
		"at the cron times 0 0 1 * 1":        {"0", "0", "1", "*", "1", "00:00", "23:59"},
		"at the cron times 0 * * * 1":        {"0", "*", "*", "*", "1", "00:00", "23:59"},
		"at the cron times 0 0,12 * * *":     {"0", "0,12", "*", "*", "*", "00:00", "23:59"},
		"at the cron times 0 0 1,15 * *":     {"0", "0", "1,15", "*", "*", "00:00", "23:59"},
		"at the cron times 0 0 1 6 *":        {"0", "0", "1", "6", "*", "00:00", "23:59"},
		"every hour between 09:00 and 17:00": {"0", "*", "*", "*", "*", "09:00", "17:00"},
		"every hour between 00:00 and 06:00": {"0", "*", "*", "*", "*", "", "06:00"},
	} {
		assert.Equal(t, want, s.String())
	}
}

func TestCovers(t *testing.T) {
	assert.True(t, covers("tank/a", "tank/a", false, nil))
	assert.False(t, covers("tank/a/b", "tank/a", false, nil))
	assert.True(t, covers("tank/a/b", "tank/a", true, nil))
	assert.False(t, covers("tank/ab", "tank/a", true, nil))
	assert.False(t, covers("tank/a/b/c", "tank", true, []string{"tank/a"}))
	assert.False(t, covers("tank/a/tmp", "tank", true, []string{"*/tmp"}))
	assert.True(t, covers("tank/a", "tank", true, []string{"tank/b"}))
	assert.True(t, covers("tank/a/tmp/x", "tank", true, []string{"*/tmp"}), "a pattern is for the whole name")
	assert.False(t, covers("tank/a/b", "tank", true, []string{"tank/*"}), "a star takes in slashes")
	assert.False(t, covers("tank/a1", "tank", true, []string{"tank/a[!2]"}))
	assert.True(t, covers("tank/a", "tank", true, []string{"["}))
}

func TestReplication(t *testing.T) {
	both := func(id string, r replication) (to, from []string) {
		r.Enabled = true
		d := &dataset{ID: id}
		d.cover(nil, []replication{r})
		return d.replicatedTo, d.replicatedFrom
	}
	one := replication{Direction: "PUSH", Transport: "LOCAL", Sources: []string{"tank/media"}, Target: "fast/backup"}
	_, from := both("fast/backup", one)
	assert.Equal(t, []string{"tank/media"}, from)
	_, from = both("fast/backup/own-documents", one)
	assert.Empty(t, from, "the task doesn't write there")

	deep := one
	deep.Recursive, deep.Exclude = true, []string{"tank/media/tmp"}
	_, from = both("fast/backup/films", deep)
	assert.Equal(t, []string{"tank/media/films"}, from)
	_, from = both("fast/backup/tmp", deep)
	assert.Empty(t, from)
	to, _ := both("tank/media/films", deep)
	assert.Equal(t, []string{"fast/backup/films"}, to)

	many := replication{Direction: "PUSH", Transport: "SSH", Sources: []string{"tank/a", "tank/b/c"}, Target: "vault/nas"}
	to, from = both("tank/b/c", many)
	assert.Equal(t, []string{"vault/nas/b/c on another system"}, to)
	assert.Empty(t, from)
	_, from = both("vault/nas/b", many)
	assert.Empty(t, from, "the target of a push is not here")
	many.Direction = "PULL"
	to, from = both("vault/nas/b/c", many)
	assert.Equal(t, []string{"tank/b/c on another system"}, from)
	assert.Empty(t, to)
	_, from = both("vault/nas/b", many)
	assert.Empty(t, from)

	pools := replication{Direction: "PUSH", Transport: "LOCAL", Sources: []string{"tank", "fast/b"}, Target: "vault"}
	to, _ = both("fast/b", pools)
	assert.Equal(t, []string{"vault/fast/b"}, to)
	_, from = both("vault/tank", pools)
	assert.Equal(t, []string{"tank"}, from)
}

func TestAppsPoolTakenAway(t *testing.T) {
	f := newFake(t)
	f.answers["docker.status"], f.leftover = obj{"status": "UNCONFIGURED"}, "fast/ix-apps"
	const says = "Marmot can't read the apps, because no pool is chosen for them in TrueNAS. The pool fast still has what earlier apps kept there, so choose it again to get them back."
	got, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, []string{"App: " + says}, got.notRead)
	_, err = execute(t, f, toolApp, obj{"name": "jellyfin"})
	require.ErrorContains(t, err, says)
	out, _ := read(t, f, toolHealth, nil)
	assert.Equal(t, []any{says}, out["not_read"])

	assert.NotContains(t, f.calls, "pool.dataset.snapshot_count", "which would fill the log of TrueNAS")

	f.refuse["zfs.resource.query"] = "ENOMETHOD"
	got, err = run(t, f)
	require.NoError(t, err)
	assert.Equal(t, []string{"App: " + says}, got.notRead, "TrueNAS 25.04 has only the count of snapshots")
	f.leftover = ""
	got, err = run(t, f)
	require.NoError(t, err)
	assert.Empty(t, got.notRead)

	f.refuse["zfs.resource.query"] = "EFAULT"
	_, err = run(t, f)
	require.ErrorContains(t, err, "EFAULT", "a failure is not the answer that there are no apps")
	f.refuse["zfs.resource.query"] = "EINVAL"
	_, err = run(t, f)
	require.NoError(t, err)
	delete(f.refuse, "zfs.resource.query")
	got, err = run(t, f)
	require.NoError(t, err)
	assert.Empty(t, got.notRead, "a server that never had apps")

	f.edit("pool.query", "fast", obj{"status": "OFFLINE", "topology": nil})
	_, err = execute(t, f, toolApp, obj{"name": "jellyfin"})
	require.ErrorContains(t, err, "the state of the pool fast is OFFLINE")
	f.refuse["pool.query"] = "EACCES"
	_, err = execute(t, f, toolApp, obj{"name": "jellyfin"})
	require.ErrorContains(t, err, "Marmot can't read the pools")
}

func TestDiskIdentity(t *testing.T) {
	f := newFake(t)
	f.items["disk.query"] = []obj{diskOf("sda", "SAME", "tank"), diskOf("sdb", "SAME", "tank")}
	f.edit("disk.query", "sda", obj{"identifier": "{serial_lunid}SAME_1"})
	f.edit("disk.query", "sdb", obj{"identifier": "{serial_lunid}SAME_2"})
	before, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, "sda", before.assets["disk/truenas/nas.same_1"].Metadata["device"])
	f.items["disk.query"][0]["name"], f.items["disk.query"][1]["name"] = "sdb", "sda"
	after, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, "sdb", after.assets["disk/truenas/nas.same_1"].Metadata["device"], "the same disk keeps its name when the devices swap")
	assert.Len(t, after.assets, len(before.assets))
}

func TestLockedShareAndPausedScrub(t *testing.T) {
	f := newFake(t)
	f.edit("pool.dataset.query", "tank/media", obj{"locked": true, "encrypted": true})
	f.edit("pool.query", "tank", obj{"scan": obj{"function": "SCRUB", "state": "SCANNING", "start_time": date("2026-12-20T00:00:00Z"), "pause": date("2026-12-21T00:00:00Z"), "end_time": nil}})
	got, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, false, got.assets["share/truenas/nas.smb.media"].Metadata["reachable"])
	assert.Equal(t, true, got.assets["share/truenas/nas.smb.media"].Metadata["enabled"])
	f.edit("pool.dataset.query", "tank", obj{"locked": true})
	f.items["sharing.smb.query"][0]["path"] = "/mnt/tank"
	root, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, false, root.assets["share/truenas/nas.smb.media"].Metadata["reachable"])
	assert.Equal(t, "scrub paused since 2026-12-21", got.assets["pool/truenas/nas.tank"].Metadata["last_scan"])
}

// losses are the assets and links of a full run that a later one neither sends nor names, which Marmot removes. It keeps a link when one of its ends is kept or named without a type.
func losses(full, part found, notRead []pluginsdk.NotRead) []string {
	short := func(mrn string) string { return strings.TrimPrefix(mrn, "mrn://asset/") }
	kept, named := map[string]bool{}, map[string]bool{}
	var keep func(mrn string)
	keep = func(mrn string) {
		if kept[mrn] {
			return
		}
		kept[mrn] = true
		for _, e := range full.edges {
			if below, ok := strings.CutPrefix(e, mrn+" "+edgeContains+" "); ok {
				keep(below)
			}
		}
	}
	for _, p := range notRead {
		if p.Type == "" {
			named[short(p.Under)] = true
			keep(short(p.Under))
			continue
		}
		for mrn, a := range full.assets {
			if a.Type == p.Type {
				keep(mrn)
			}
		}
	}
	var out []string
	for mrn := range full.assets {
		if _, sent := part.assets[mrn]; !sent && !kept[mrn] {
			out = append(out, mrn)
		}
	}
	keeps := func(end string) bool {
		_, sent := part.assets[end]
		return named[end] || kept[end] && !sent
	}
	for _, e := range full.edges {
		ends := strings.Split(e, " ")
		if !slices.Contains(part.edges, e) && !keeps(ends[0]) && !keeps(ends[len(ends)-1]) {
			out = append(out, e)
		}
	}
	return out
}

func TestNothingIsLostUnnamed(t *testing.T) {
	broken := map[string]func(*fake){}
	for _, method := range []string{"pool.query", "pool.dataset.query", "pool.snapshottask.query", "replication.query", "disk.query", "service.query", "sharing.smb.query", "sharing.nfs.query", "docker.status", "docker.config", "app.query", "vm.query", "container.query"} {
		broken[method] = func(f *fake) { f.refuse[method] = "EACCES" }
	}
	for _, state := range []string{"OFFLINE", "UNAVAIL", "FAULTED", "SUSPENDED", "REMOVED", "ONLINE"} {
		broken["pool "+state] = func(f *fake) {
			f.edit("pool.query", "fast", obj{"status": state, "healthy": false})
			f.items["pool.dataset.query"] = slices.DeleteFunc(f.items["pool.dataset.query"], func(d obj) bool { return d["pool"] == "fast" })
			f.edit("disk.query", "nvme0n1", obj{"pool": nil})
		}
	}
	for name, breaks := range broken {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.items["sharing.smb.query"] = append(f.items["sharing.smb.query"], obj{"name": "Plain", "path": "/mnt/fast/plain", "enabled": true}, obj{"name": "Backup", "path": "/mnt/fast/backup", "enabled": true})
			full, err := run(t, f)
			require.NoError(t, err)
			breaks(f)
			part, err := run(t, f)
			require.NoError(t, err)
			res, err := (&Source{}).Discover(t.Context(), f.config())
			require.NoError(t, err)
			require.NotEmpty(t, res.NotRead)
			assert.Empty(t, losses(full, part, res.NotRead))
		})
	}
}
