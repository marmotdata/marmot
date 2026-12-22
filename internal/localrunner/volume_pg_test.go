//go:build linux

package localrunner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// The runner is handed none of the MARMOT_ variables, so whatever it needs of them has to reach it another way.
func TestTheRunnerGoesByTheServersSettings(t *testing.T) {
	const secret = "server-encryption-key-value"
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", secret)
	t.Setenv("HTTPS_PROXY", "http://proxy.internal:3128")
	t.Setenv("SSL_CERT_FILE", "/etc/ssl/ours.pem")
	for name, env := range map[string]map[string]string{
		"default":          {},
		"plugins":          {plugin.PluginsDirEnvVar: "/var/lib/marmot/plugins"},
		"cache":            {plugin.CacheDirEnvVar: "/srv/cache"},
		"both, one nearby": {plugin.PluginsDirEnvVar: "plugins-here", plugin.CacheDirEnvVar: "/srv/cache"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			s := r.pipeline("p")
			runner := r.idleServer("one")
			_, err := runner.Tools().Set(r.ctx, s.ID, []string{"set_count"}, nil, nil)
			require.NoError(t, err)

			paths := []string{r.state, "/etc/passwd"}
			t.Setenv("SHOW_PATHS", strings.Join(paths, ":"))
			self, err := os.Executable()
			require.NoError(t, err)
			cmd := exec.Command(self, showSettings) //nolint:gosec // G204: this test's own binary
			cmd.Env = plugin.EnvForPlugins(os.Environ())
			cmd.Stderr = os.Stderr
			in, err := cmd.StdinPipe()
			require.NoError(t, err)
			go func(f *frame) { _ = writeFrame(in, f); _ = in.Close() }(r.frameFor(runner))
			out, err := cmd.Output()
			require.NoError(t, err)
			var child settings
			require.NoError(t, json.Unmarshal(out, &child), string(out))

			server := settingsHere(paths)
			assert.Equal(t, server.Plugins, child.Plugins)
			assert.Equal(t, server.Cache, child.Cache)
			assert.Equal(t, "http://proxy.internal:3128", child.Proxy)
			assert.Equal(t, server.Env, child.Env, "proxy, certificate and cloud variables")
			assert.Contains(t, child.Env, "SSL_CERT_FILE=/etc/ssl/ours.pem")
			assert.Equal(t, map[string]bool{r.state: true, "/etc/passwd": false}, child.FileAllowed)
			assert.NotContains(t, string(out), secret)
		})
	}
}

// A Kubernetes emptyDir's root is world-writable, and with an fsGroup it hands its group on too.
func TestPluginsOnAVolumeAnyoneMayWriteTo(t *testing.T) {
	for name, mode := range map[string]os.FileMode{"emptyDir": 0o777, "emptyDir with fsGroup": 0o777 | os.ModeSetgid, "claim with fsGroup": 0o775 | os.ModeSetgid} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.asMount(r.onVolume(mode))
			s := r.pipeline("p")
			runner := r.server("plugins", time.Millisecond)
			r.turnOn(runner, s)
			r.servingNow(runner, "p")
			require.NoError(t, r.execute(runner, r.approved(runner, r.call("p", 3, "a"), time.Now(), "bob")))
			assert.Equal(t, "3", r.counter())
			assert.Empty(t, runner.State().Problems)
		})
	}
}

func TestWhatOthersMayWriteIsStillRefusedOnAVolume(t *testing.T) {
	for name, tc := range map[string]struct {
		path func(r *rig, runner *Runner) string
		mode os.FileMode
		says string
	}{
		"the binary":                {func(r *rig, _ *Runner) string { return r.pluginBin }, 0o777, "world-writable"},
		"a directory of the binary": {func(r *rig, _ *Runner) string { return filepath.Dir(r.pluginBin) }, 0o777, "world-writable"},
		"the plugins directory":     {func(r *rig, _ *Runner) string { return filepath.Join(r.dir, "plugins") }, 0o777, "set MARMOT_PLUGINS_DIR to a directory inside the volume"},
		"the policy file":           {func(_ *rig, runner *Runner) string { return runner.policyFile() }, 0o666, "world-writable"},
		"the audit files":           {func(_ *rig, runner *Runner) string { return runner.auditDir() }, 0o777, "world-writable"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.asMount(r.onVolume(0o777))
			s := r.pipeline("p")
			runner := r.idleServer("plugins")
			_, err := runner.Tools().Set(r.ctx, s.ID, []string{"set_count"}, nil, nil)
			require.NoError(t, err)
			require.NoError(t, runner.ensurePolicyFile())
			chmod(t, tc.path(r, runner), tc.mode)
			r.refusedWith(r.server("plugins", time.Millisecond), tc.says)
		})
	}
}

// Without a mount or the sticky bit, whoever writes to the directory above can move the policy file's away and get the default policy back.
func TestADirectoryThatOthersCanMoveIsRefused(t *testing.T) {
	r := newRig(t)
	volume := r.onVolume(0o777)
	s := r.pipeline("p")
	runner := r.server("plugins", time.Millisecond)
	r.turnOn(runner, s)
	r.refusedWith(runner, "chmod o-w "+filepath.Base(volume))
	assert.NotContains(t, runner.State().Message, volume, "where it is stays in the log")
	assert.NoFileExists(t, runner.policyFile())
	chmod(t, volume, 0o777|os.ModeSticky)
	r.servingNow(runner, "p")
}

func TestAboveIsCheckedAsFarAsTheMount(t *testing.T) {
	top := t.TempDir()
	dir := filepath.Join(top, "shared", "ours", "plugins")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, checkAbove(dir))
	chmod(t, filepath.Join(top, "shared"), 0o777)
	require.ErrorContains(t, checkAbove(dir), "shared is world-writable")

	link := filepath.Join(top, "link")
	require.NoError(t, os.Symlink(dir, link))
	require.ErrorContains(t, checkAbove(link), "shared is world-writable", "where the link leads")
	safe := filepath.Join(top, "safe")
	require.NoError(t, os.Mkdir(safe, 0o700))
	exposed := filepath.Join(top, "shared", "link")
	require.NoError(t, os.Symlink(safe, exposed))
	require.ErrorContains(t, checkAbove(exposed), "shared is world-writable", "where the link is")

	assert.True(t, mountRoot("/proc"))
	assert.False(t, mountRoot("/proc/self"))
	assert.False(t, mountRoot(top))
}

// Whoever can write where a link is can point it elsewhere, whatever is mounted where it leads.
func TestALinkToAVolumeIsCheckedWhereItIs(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	volume, open, safe := filepath.Join(top, "volume"), filepath.Join(top, "open"), filepath.Join(top, "safe")
	for _, dir := range []string{filepath.Join(volume, "plugins"), open, safe} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	chmod(t, volume, 0o777)
	chmod(t, open, 0o777)
	link := func(at, to string) string {
		require.NoError(t, os.Symlink(to, at))
		return filepath.Join(at, "plugins")
	}
	exposed, inside := link(filepath.Join(open, "link"), volume), link(filepath.Join(volume, "link"), ".")
	relative, chained := link(filepath.Join(safe, "relative"), "../volume"), link(filepath.Join(safe, "chained"), "../open/link")

	was := isMountRoot
	t.Cleanup(func() { isMountRoot = was })
	for name, mounted := range map[string]func(string) bool{
		"as the kernel says":        func(path string) bool { return path == volume || was(path) },
		"as one that follows links": func(path string) bool { to, _ := filepath.EvalSymlinks(path); return to == volume || was(path) },
	} {
		isMountRoot = mounted
		assert.NoError(t, checkAbove(filepath.Join(volume, "plugins")), name)
		assert.NoError(t, checkAbove(inside), "%s: a link in the volume", name)
		assert.NoError(t, checkAbove(relative), "%s: a link that only we can change", name)
		assert.ErrorContains(t, checkAbove(exposed), "open is world-writable", name)
		assert.ErrorContains(t, checkAbove(filepath.Dir(exposed)), "open is world-writable", "%s: the link itself", name)
		assert.ErrorContains(t, checkAbove(chained), "open is world-writable", "%s: a link on the way", name)
	}
	chmod(t, open, 0o777|os.ModeSticky)
	assert.NoError(t, checkAbove(exposed), "nobody else can replace it")

	toMount := filepath.Join(safe, "proc")
	require.NoError(t, os.Symlink("/proc", toMount))
	assert.False(t, mountRoot(toMount), "the link is no mount")
	assert.False(t, onOtherDevice(toMount), "nor on an older kernel")
	loop := filepath.Join(safe, "loop")
	require.NoError(t, os.Symlink("loop", loop))
	assert.ErrorContains(t, checkAbove(loop), "too many links")
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.Chmod(path, mode))
}

func (r *rig) refusedWith(runner *Runner, message string) {
	r.t.Helper()
	require.Eventually(r.t, func() bool {
		state, err := json.Marshal(runner.State())
		return err == nil && !runner.State().Healthy && strings.Contains(string(state), message)
	}, 30*time.Second, 50*time.Millisecond, "state: %+v", runner.State())
}

// onVolume lays r out as the chart does, with everything in a plugins directory that Marmot made at the root of a volume with mode, and returns that root.
func (r *rig) onVolume(mode os.FileMode) string {
	r.t.Helper()
	was := r.pluginBin
	r.dir = filepath.Join(r.t.TempDir(), "volume")
	require.NoError(r.t, os.Mkdir(r.dir, 0o700))
	chmod(r.t, r.dir, mode)
	r.t.Setenv(plugin.PluginsDirEnvVar, filepath.Join(r.dir, "plugins"))
	r.pluginBin = filepath.Join(plugin.CacheDir(), "registry", "faketools", filepath.Base(was))
	require.NoError(r.t, os.MkdirAll(filepath.Dir(r.pluginBin), 0o755)) //nolint:gosec // G301: as the installer makes it
	data, err := os.ReadFile(was)                                       //nolint:gosec // G304: the plugin this test built
	require.NoError(r.t, err)
	require.NoError(r.t, os.WriteFile(r.pluginBin, data, 0o755)) //nolint:gosec // G306: a program
	require.NoError(r.t, plugin.ReplaceBinary("faketools", r.pluginBin))
	r.t.Cleanup(func() { require.NoError(r.t, plugin.ReplaceBinary("faketools", was)) })
	return r.dir
}

// asMount has volume count as mounted for the rest of the test, since mounting one takes rights a test does not have.
func (r *rig) asMount(volume string) {
	was := isMountRoot
	isMountRoot = func(path string) bool { return path == volume || was(path) }
	r.t.Cleanup(func() { isMountRoot = was })
}
