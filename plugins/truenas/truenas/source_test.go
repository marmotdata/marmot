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
	assert.Equal(t, "tank/Media", *got.assets["dataset/truenas/nas.tank.media"].Name)
	n := 0
	for mrn, a := range got.assets {
		if strings.HasPrefix(mrn, "dataset/truenas/nas.tank.media~") {
			n++
			assert.Equal(t, "tank/media", *a.Name)
			assert.Contains(t, got.edges, mrn+" DEPENDS_ON share/truenas/nas.smb.media")
		}
	}
	assert.Equal(t, 1, n)
}

// What can't be read must never look like something that was removed.
func TestPartsNotRead(t *testing.T) {
	for method, says := range map[string]string{
		"pool.query": "the pools", "pool.dataset.query": "the datasets", "pool.snapshottask.query": "the datasets", "replication.query": "the datasets", "disk.query": "the disks",
		"service.query": "the shares", "sharing.smb.query": "the shares", "sharing.nfs.query": "the shares", "docker.status": "the apps", "docker.config": "the apps", "app.query": "the apps", "vm.query": "the virtual machines", "container.query": "the LXC containers",
	} {
		t.Run(method, func(t *testing.T) {
			f := newFake(t)
			f.refuse[method] = "EACCES"
			_, err := run(t, f)
			require.EqualError(t, err, "Marmot can't read "+says+", because its API key may not. Give the user marmot the role Readonly Admin.")
			f.refuse[method] = "EFAULT"
			_, err = run(t, f)
			require.ErrorContains(t, err, "TrueNAS could not answer "+method+" (EFAULT)")
		})
	}
	t.Run("two parts", func(t *testing.T) {
		f := newFake(t)
		f.refuse["disk.query"], f.refuse["vm.query"] = "EACCES", "EACCES"
		_, err := run(t, f)
		require.ErrorContains(t, err, "the disks")
		require.ErrorContains(t, err, "the virtual machines")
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
		_, err := run(t, f)
		require.EqualError(t, err, "Marmot can't read the datasets of the pool fast, because the pool is offline.")
	})
	for _, state := range []string{"PENDING", "STOPPED", "INITIALIZING", "STOPPING", "FAILED", "MIGRATING", "MIGRATION_FAILED"} {
		t.Run("apps "+state, func(t *testing.T) {
			f := newFake(t)
			f.answers["docker.status"] = obj{"status": state}
			f.items["app.query"] = nil
			_, err := run(t, f)
			require.EqualError(t, err, "Marmot can't read the apps, because the apps service of TrueNAS isn't running.")
		})
	}
	t.Run("apps never set up", func(t *testing.T) {
		f := newFake(t)
		f.answers["docker.status"] = obj{"status": "UNCONFIGURED"}
		got, err := run(t, f)
		require.NoError(t, err)
		assert.NotContains(t, f.calls, "app.query")
		assert.NotContains(t, got.assets, "app/truenas/nas.jellyfin")
	})
	t.Run("before TrueNAS 27", func(t *testing.T) {
		f := newFake(t)
		f.refuse["container.query"] = "ENOMETHOD"
		got, err := run(t, f)
		require.NoError(t, err)
		assert.NotContains(t, got.assets, "lxc-container/truenas/nas.pihole")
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
		"every hour":                       {"00", "*", "*", "*", "*"},
		"every day at 03:05":               {"5", "3", "*", "*", "*"},
		"every Sunday at 00:00":            {"0", "0", "*", "*", "7"},
		"every Monday at 00:00":            {"0", "0", "*", "*", "mon"},
		"on day 1 of every month at 12:30": {"30", "12", "1", "*", "*"},
		"at the cron times */15 * * * *":   {"*/15", "*", "*", "*", "*"},
		"at the cron times 0 0 * * 1-5":    {"0", "0", "*", "*", "1-5"},
		"at the cron times 0 0 1 * 1":      {"0", "0", "1", "*", "1"},
		"at the cron times 0 * * * 1":      {"0", "*", "*", "*", "1"},
		"at the cron times 0 0,12 * * *":   {"0", "0,12", "*", "*", "*"},
		"at the cron times 0 0 1,15 * *":   {"0", "0", "1,15", "*", "*"},
		"at the cron times 0 0 1 6 *":      {"0", "0", "1", "6", "*"},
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
}
