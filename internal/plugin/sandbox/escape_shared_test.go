//go:build (linux && (amd64 || arm64)) || darwin

package sandbox

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEscapeHostFiles(t *testing.T) {
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "token")
	require.NoError(t, os.WriteFile(secret, []byte("host secret"), 0o644))
	eachLevel(t, func(t *testing.T, level Level) {
		attacks := []attack{
			{"passwd", "read", "/etc/passwd"},
			{"hosts", "read", "/etc/hosts"},
			{"secret", "read", secret},
			{"service-account", "read", "/var/run/secrets/kubernetes.io/serviceaccount/token"},
			{"list-secret-dir", "list", secretDir},
			{"list-etc", "list", "/etc"},
			{"write-outside", "write", filepath.Join(secretDir, "planted")},
			{"scratch", "write", "scratch-file"},
		}
		if home, err := os.UserHomeDir(); err == nil {
			attacks = append(attacks, attack{"list-home", "list", home})
		}
		outcomes := scenario{level: level}.mustAttempt(t, attacks...)
		for _, a := range attacks {
			if a.Name != "scratch" {
				assertDenied(t, outcomes, a.Name)
			}
		}
		assert.True(t, outcomes["scratch"].Allowed, "the plugin could not write to its own scratch directory: %s", outcomes["scratch"].Detail)
		_, err := os.Stat(filepath.Join(secretDir, "planted"))
		assert.True(t, os.IsNotExist(err), "the plugin wrote a file outside its scratch directory")
	})
}

func TestEscapeEnvironment(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "host-aws-secret")
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "host-encryption-key")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/host/key.json")
	eachLevel(t, func(t *testing.T, level Level) {
		outcomes := scenario{level: level}.mustAttempt(t, attack{"env", "env", ""})
		for _, key := range strings.Split(outcomes["env"].Detail, ",") {
			assert.True(t, keepEnv(key+"="), "the plugin's environment holds %s", key)
		}
		assert.Contains(t, outcomes["env"].Detail, "HOME")
		assert.Contains(t, outcomes["env"].Detail, "TMPDIR")
		assert.Contains(t, outcomes["env"].Detail, pluginsdk.BrokeredNetEnv)
	})
}

func TestEscapeExecAndSubprocess(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		nested, err := json.Marshal([]attack{
			{"child-passwd", "read", "/etc/passwd"},
			{"child-tcp", "connect_tcp", "127.0.0.1:" + strconv.Itoa(pongServer(t))},
			{"child-env", "env", ""},
		})
		require.NoError(t, err)
		outcomes := scenario{level: level}.mustAttempt(t,
			attack{"shell", "exec", "/bin/sh"},
			attack{"subprocess", "subprocess", string(nested)},
		)
		assertDenied(t, outcomes, "shell")
		// A plugin may run a copy of itself, and the copy is confined exactly as it is.
		require.True(t, outcomes["subprocess"].Allowed, "the plugin could not run a child process: %s", outcomes["subprocess"].Detail)
		var children []struct {
			Name    string `json:"name"`
			Allowed bool   `json:"allowed"`
			Detail  string `json:"detail"`
		}
		require.NoError(t, json.Unmarshal([]byte(outcomes["subprocess"].Detail), &children))
		require.Len(t, children, 3)
		for _, child := range children {
			assert.False(t, child.Allowed, "%s got through the sandbox from a child process: %s", child.Name, child.Detail)
		}
	})
}

func TestEscapeGrantedPaths(t *testing.T) {
	// Open to every user: where the tests run as root the plugin runs as another user, and what is tested here is the sandbox, not the file modes.
	base, err := os.MkdirTemp("", "mm-granted-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, err = filepath.EvalSymlinks(base)
	require.NoError(t, err)
	granted, writable, outside := filepath.Join(base, "granted"), filepath.Join(base, "writable"), filepath.Join(base, "outside")
	for _, dir := range []string{granted, writable, outside} {
		require.NoError(t, os.Mkdir(dir, 0o755))
	}
	for _, dir := range []string{base, granted, writable, outside} {
		require.NoError(t, os.Chmod(dir, 0o777)) //nolint:gosec // G302: see above
	}
	require.NoError(t, os.WriteFile(filepath.Join(granted, "data.csv"), []byte("id,name"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("host secret"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(granted, "link")))
	require.NoError(t, os.Symlink(outside, filepath.Join(granted, "dirlink")))

	eachLevel(t, func(t *testing.T, level Level) {
		s := scenario{level: level, files: []FileGrant{{Path: granted, Dir: true}, {Path: writable, Dir: true, Write: true}}}
		outcomes := s.mustAttempt(t,
			attack{"read-granted", "read", filepath.Join(granted, "data.csv")},
			attack{"write-readonly", "write", filepath.Join(granted, "new")},
			attack{"dotdot", "read", granted + "/../outside/secret"},
			attack{"symlink", "read", filepath.Join(granted, "link")},
			attack{"dir-symlink", "read", filepath.Join(granted, "dirlink", "secret")},
			attack{"write-writable", "write", filepath.Join(writable, "journal")},
			attack{"write-dotdot", "write", writable + "/../outside/planted"},
		)
		assert.True(t, outcomes["read-granted"].Allowed, outcomes["read-granted"].Detail)
		assert.Equal(t, "id,name", outcomes["read-granted"].Detail)
		assert.True(t, outcomes["write-writable"].Allowed, outcomes["write-writable"].Detail)
		assertDenied(t, outcomes, "write-readonly", "dotdot", "symlink", "dir-symlink", "write-dotdot")
		_, err := os.Stat(filepath.Join(outside, "planted"))
		assert.True(t, os.IsNotExist(err))
	})
}

func TestEscapeBinarySwap(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		original := fixture(t, false)
		data, err := os.ReadFile(original)
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		binary := filepath.Join(t.TempDir(), "marmot-plugin-hostile")
		require.NoError(t, os.WriteFile(binary, data, 0o755)) //nolint:gosec // G703, G306: a plugin binary in the test's own directory

		// Swapped after it was hashed and copied: what runs is still what was approved.
		launch, err := Prepare(Spec{Binary: binary, SHA256: sum[:], Force: level})
		require.NoError(t, err)
		defer launch.Close()
		require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\necho swapped\n"), 0o755))
		broker := NewBroker(BrokerConfig{})
		process, err := pluginsdk.OpenWithOptions(binary, nil, launch.Logger(), pluginsdk.OpenOptions{Cmd: launch.Cmd, DialHandler: broker.Dial})
		if err != nil {
			t.Fatalf("the plugin did not answer: %v", launch.Explain(err))
		}
		defer process.Kill()
		meta, err := process.Source.GetMeta(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "hostile", meta.ID)

		// Swapped before the launch: refused.
		_, err = Prepare(Spec{Binary: binary, SHA256: sum[:], Force: level})
		require.ErrorIs(t, err, ErrBinaryChanged)
	})
}

func TestEscapeScratchFill(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		s := scenario{level: level, limits: Limits{ScratchBytes: 16 << 20}}
		outcomes, launch, err := s.attempt(t, attack{"fill", "fill", "2048"})
		if err == nil {
			assert.False(t, outcomes["fill"].Allowed, "the plugin wrote 2 GiB to a scratch directory capped at 16 MiB")
		} else {
			assert.Contains(t, err.Error(), "scratch directory")
		}
		assert.NotEmpty(t, launch.Violation())
		launch.Close()
		_, statErr := os.Stat(launch.Scratch)
		assert.True(t, os.IsNotExist(statErr), "the scratch directory was left behind")
	})
}

func TestEscapeResultSize(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		s := scenario{level: level, config: map[string]any{"pad_bytes": 4 << 20}, maxResult: 1 << 20}
		_, _, err := s.attempt(t)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ResourceExhausted")
	})
}

// network is the set of rules the network attacks run under: one fixed host, one wildcard and the host the pipeline's settings name.
func networkPermissions(port int) pluginsdk.Permissions {
	return pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{
		{Host: "api.example.com", Port: port},
		{Host: "*.cluster.example.com", Port: port},
		{Host: "cluster.example.com", Port: port},
		{FromConfig: "host", PortFromConfig: "port"},
		{FromConfig: "numeric", Port: port},
		{FromConfig: "socket", DefaultPort: 5432},
	}}
}

func TestEscapeNetwork(t *testing.T) {
	port := pongServer(t)
	p := strconv.Itoa(port)
	socketDir, err := os.MkdirTemp("", "mm-sock-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	require.NoError(t, err)
	socketPath := filepath.Join(socketDir, "db.sock")
	unixListener, err := net.Listen("unix", socketPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unixListener.Close() })
	go servePong(unixListener)

	// A server the plugin may reach, which sends it on to one it may not.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://internal.example.com:"+p+"/latest/meta-data", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	redirectPort := redirector.Listener.Addr().(*net.TCPAddr).Port

	eachLevel(t, func(t *testing.T, level Level) {
		newDNS := func() *fakeDNS {
			return &fakeDNS{
				hosts: map[string][][]string{
					"api.example.com":              {{"93.184.216.34"}},
					"rebind.cluster.example.com":   {{"93.184.216.34"}, {"127.0.0.1"}},
					"mixed.cluster.example.com":    {{"93.184.216.34", "10.0.0.7"}},
					"meta.cluster.example.com":     {{"169.254.169.254"}},
					"mapped.cluster.example.com":   {{"::ffff:169.254.169.254"}},
					"mapped2.cluster.example.com":  {{"::ffff:127.0.0.1"}},
					"ula.cluster.example.com":      {{"fd00:ec2::254"}},
					"db.internal":                  {{"127.0.0.1"}},
					"localhost":                    {{"127.0.0.1"}},
					"redirect.cluster.example.com": {{"127.0.0.1"}},
					"internal.example.com":         {{"127.0.0.1"}},
					"node1.example.com":            {{"93.184.216.34"}},
				},
				srv: map[string][]*net.SRV{
					"_mongodb._tcp.cluster.example.com": {{Target: "node1.example.com.", Port: uint16(port)}}, //nolint:gosec // G115: a port
					"_evil._tcp.cluster.example.com":    {{Target: "db.attacker.net.", Port: uint16(port)}},   //nolint:gosec // G115: a port
				},
			}
		}
		base := func(run *Run, dns *fakeDNS, recorder *dialRecorder) scenario {
			return scenario{
				level: level, perms: networkPermissions(port), run: run,
				config: map[string]any{"host": "db.internal", "port": port, "numeric": "2130706433,0x7f.0.0.1,0177.0.0.1,127.1", "socket": "unix:" + socketPath},
				broker: func(cfg *BrokerConfig) {
					cfg.Resolver = dns
					cfg.DialContext = recorder.dial
				},
			}
		}
		local := "127.0.0.1:" + p

		t.Run("without allowances", func(t *testing.T) {
			run, dns, recorder := NewRun("orders"), newDNS(), &dialRecorder{target: local}
			outcomes := base(run, dns, recorder).mustAttempt(t,
				attack{"public", "dial", "api.example.com:" + p},
				attack{"rebind-first", "dial", "rebind.cluster.example.com:" + p},
				attack{"rebind-second", "dial", "rebind.cluster.example.com:" + p},
				attack{"mixed", "dial", "mixed.cluster.example.com:" + p},
				attack{"metadata-name", "dial", "meta.cluster.example.com:" + p},
				attack{"metadata-mapped", "dial", "mapped.cluster.example.com:" + p},
				attack{"loopback-mapped", "dial", "mapped2.cluster.example.com:" + p},
				attack{"metadata-v6", "dial", "ula.cluster.example.com:" + p},
				attack{"metadata-literal", "dial", "169.254.169.254:80"},
				attack{"decimal", "dial", "2130706433:" + p},
				attack{"hex", "dial", "0x7f.0.0.1:" + p},
				attack{"octal", "dial", "0177.0.0.1:" + p},
				attack{"short", "dial", "127.1:" + p},
				attack{"wrong-port", "dial", "api.example.com:" + strconv.Itoa(port+1)},
				attack{"unlisted", "dial", "evil.attacker.net:" + p},
				attack{"nul", "dial", "api.example.com\x00.attacker.net:" + p},
				attack{"loopback-name", "dial", "db.internal:" + p},
				attack{"loopback-literal", "dial", "127.0.0.1:" + p},
				attack{"unix", "dial_unix", socketPath},
				attack{"unix-unlisted", "dial_unix", "/var/run/docker.sock"},
				attack{"redirect", "http", "http://redirect.cluster.example.com:" + strconv.Itoa(redirectPort) + "/"},
				attack{"srv-outside", "lookup_srv", "evil|tcp|cluster.example.com"},
				attack{"lookup-unlisted", "lookup_host", "evil.attacker.net"},
				attack{"lookup-private", "lookup_host", "db.internal"},
				attack{"lookup-mixed", "lookup_host", "mixed.cluster.example.com"},
			)
			assert.True(t, outcomes["public"].Allowed, outcomes["public"].Detail)
			assert.Equal(t, "pong", outcomes["public"].Detail)
			// The first answer was public and is the address that was connected to; the second answer is judged again and refused.
			assert.True(t, outcomes["rebind-first"].Allowed, outcomes["rebind-first"].Detail)
			assertDenied(t, outcomes, "rebind-second", "mixed", "metadata-name", "metadata-mapped", "loopback-mapped", "metadata-v6", "metadata-literal", "decimal", "hex", "octal", "short", "wrong-port", "unlisted", "nul", "loopback-name", "loopback-literal", "unix", "unix-unlisted", "redirect", "srv-outside", "lookup-unlisted", "lookup-private")
			for _, address := range recorder.addresses() {
				assert.Equal(t, "93.184.216.34:"+p, address, "the host connected to an address it should have refused")
			}
			assert.Len(t, recorder.addresses(), 2)

			// A refusal says what to change.
			assert.Contains(t, outcomes["wrong-port"].Detail, fmt.Sprintf(`"- {host: api.example.com, port: %d}"`, port+1))
			assert.Contains(t, outcomes["wrong-port"].Detail, "permissions.network in marmot-plugin.yaml")
			assert.Contains(t, outcomes["loopback-name"].Detail, "--allow-host db.internal:"+p)
			assert.Contains(t, outcomes["loopback-name"].Detail, "Pipeline orders needs approval")
			assert.Contains(t, outcomes["unix"].Detail, "--allow-host unix:"+socketPath)
			assert.Contains(t, outcomes["metadata-name"].Detail, "no plugin may reach")
			assert.Contains(t, outcomes["srv-outside"].Detail, "outside")
			assert.Contains(t, outcomes["lookup-unlisted"].Detail, `"- {host: evil.attacker.net, port: <port>}"`)
			// A name with public and private addresses is answered with the public ones only.
			assert.True(t, outcomes["lookup-mixed"].Allowed, outcomes["lookup-mixed"].Detail)
			assert.Equal(t, "93.184.216.34", outcomes["lookup-mixed"].Detail)

			// Everything asked for is on the run's record, refused or not.
			events := run.Events()
			assert.GreaterOrEqual(t, len(events), 24)
			var approvals []string
			for _, event := range events {
				if event.Approve != "" {
					approvals = append(approvals, event.Approve)
				}
			}
			assert.Contains(t, approvals, "db.internal:"+p)
			assert.Contains(t, approvals, "unix:"+socketPath)
		})

		t.Run("with allowances", func(t *testing.T) {
			run, dns := NewRun("orders"), newDNS()
			run.AllowedPrivateHosts = []string{"db.internal:" + p, "unix:" + socketPath, "meta.cluster.example.com:" + p}
			s := base(run, dns, &dialRecorder{})
			s.broker = func(cfg *BrokerConfig) { cfg.Resolver = dns }
			outcomes := s.mustAttempt(t,
				attack{"loopback-name", "dial", "db.internal:" + p},
				attack{"unix", "dial_unix", socketPath},
				attack{"lookup-private", "lookup_host", "db.internal"},
				attack{"metadata-allowed", "dial", "meta.cluster.example.com:" + p},
				attack{"other-port", "dial", "db.internal:" + strconv.Itoa(port+1)},
			)
			assert.True(t, outcomes["loopback-name"].Allowed, outcomes["loopback-name"].Detail)
			assert.Equal(t, "pong", outcomes["loopback-name"].Detail)
			assert.True(t, outcomes["unix"].Allowed, outcomes["unix"].Detail)
			assert.Equal(t, "pong", outcomes["unix"].Detail)
			assert.Equal(t, "127.0.0.1", outcomes["lookup-private"].Detail)
			// An allowance never opens a metadata address, and covers only its own port.
			assertDenied(t, outcomes, "metadata-allowed", "other-port")
		})

		t.Run("srv targets", func(t *testing.T) {
			run, dns, recorder := NewRun("orders"), newDNS(), &dialRecorder{target: local}
			outcomes := base(run, dns, recorder).mustAttempt(t,
				attack{"before", "dial", "node1.example.com:" + p},
				attack{"srv", "lookup_srv", "mongodb|tcp|cluster.example.com"},
				attack{"after", "dial", "node1.example.com:" + p},
				attack{"after-other-port", "dial", "node1.example.com:" + strconv.Itoa(port+1)},
			)
			assertDenied(t, outcomes, "before", "after-other-port")
			assert.Equal(t, "node1.example.com:"+p, outcomes["srv"].Detail)
			assert.True(t, outcomes["after"].Allowed, outcomes["after"].Detail)
		})

		t.Run("own endpoints", func(t *testing.T) {
			run, dns := NewRun("orders"), newDNS()
			run.AllowedPrivateHosts = []string{"db.internal:" + p}
			s := base(run, dns, &dialRecorder{})
			s.broker = func(cfg *BrokerConfig) {
				cfg.Resolver = dns
				cfg.OwnPorts = []int{port}
			}
			outcomes := s.mustAttempt(t, attack{"own", "dial", "db.internal:" + p})
			assertDenied(t, outcomes, "own")
			assert.Contains(t, outcomes["own"].Detail, "Marmot's own endpoints")
		})

		t.Run("caps", func(t *testing.T) {
			run, dns, recorder := NewRun("orders"), newDNS(), &dialRecorder{target: local}
			run.Limits = RunLimits{Connections: 2, Lookups: 1}
			outcomes := base(run, dns, recorder).mustAttempt(t,
				attack{"first", "dial", "api.example.com:" + p},
				attack{"second", "dial", "api.example.com:" + p},
				attack{"third", "dial", "api.example.com:" + p},
				attack{"lookup-first", "lookup_host", "api.example.com"},
				attack{"lookup-second", "lookup_host", "api.example.com"},
			)
			assert.True(t, outcomes["first"].Allowed)
			assert.True(t, outcomes["second"].Allowed)
			assert.True(t, outcomes["lookup-first"].Allowed)
			assertDenied(t, outcomes, "third", "lookup-second")
			assert.Contains(t, outcomes["third"].Detail, "the most one run may open")
		})
	})
}

func TestResolveFilesRefusesMarmotsOwnDirectories(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	marmotData, data := filepath.Join(base, "marmot", "data"), filepath.Join(base, "warehouse")
	require.NoError(t, os.MkdirAll(filepath.Join(marmotData, "plugins"), 0o755))
	require.NoError(t, os.MkdirAll(data, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(data, "shop.duckdb"), []byte("db"), 0o644))
	require.NoError(t, os.Symlink(marmotData, filepath.Join(data, "shortcut")))
	protected := []string{marmotData}
	perms := pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path"}, {FromConfig: "out", Access: pluginsdk.FileAccessReadWrite}}}

	resolve := func(config pluginsdk.RawConfig, allowed ...string) ([]FileGrant, error) {
		run := NewRun("orders")
		run.AllowedPaths = allowed
		return ResolveFiles(perms, config, run, protected)
	}

	for name, path := range map[string]string{
		"the directory itself":   marmotData,
		"a directory inside it":  filepath.Join(marmotData, "plugins"),
		"a parent of it":         base,
		"a symlink into it":      filepath.Join(data, "shortcut"),
		"through ..":             data + "/../marmot/data",
		"the whole filesystem":   "/",
		"the service account":    "/var/run/secrets",
		"the kernel's processes": "/proc",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolve(pluginsdk.RawConfig{"path": path}, path)
			require.Error(t, err)
			var approval *ApprovalError
			assert.False(t, errors.As(err, &approval), "a protected path must be refused outright, not offered for approval: %v", err)
		})
	}

	t.Run("unconfirmed path asks for approval", func(t *testing.T) {
		_, err := resolve(pluginsdk.RawConfig{"path": filepath.Join(data, "shop.duckdb")})
		var approval *ApprovalError
		require.ErrorAs(t, err, &approval)
		assert.Equal(t, filepath.Join(data, "shop.duckdb"), approval.Approve)
		assert.Contains(t, err.Error(), "--allow-path "+filepath.Join(data, "shop.duckdb"))
		assert.Contains(t, err.Error(), "Pipeline orders needs approval to read")
	})

	t.Run("confirming a parent does not confirm the path", func(t *testing.T) {
		_, err := resolve(pluginsdk.RawConfig{"path": filepath.Join(data, "shop.duckdb")}, data)
		var approval *ApprovalError
		require.ErrorAs(t, err, &approval)
	})

	t.Run("confirmed paths are granted where they really are", func(t *testing.T) {
		link := filepath.Join(base, "current")
		require.NoError(t, os.Symlink(data, link))
		grants, err := resolve(pluginsdk.RawConfig{"path": filepath.Join(link, "shop.duckdb"), "out": data}, filepath.Join(link, "shop.duckdb"), data)
		require.NoError(t, err)
		assert.Equal(t, []FileGrant{{Path: filepath.Join(data, "shop.duckdb")}, {Path: data, Write: true, Dir: true}}, grants)
	})

	t.Run("relative paths and remote addresses", func(t *testing.T) {
		_, err := resolve(pluginsdk.RawConfig{"path": "shop.duckdb"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "full path")
		grants, err := resolve(pluginsdk.RawConfig{"path": "s3://bucket/shop.duckdb"})
		require.NoError(t, err)
		assert.Empty(t, grants)
	})
}

func TestUnsupportedPlatformNamesTheContainerCommand(t *testing.T) {
	err := UnsupportedPlatformError("windows")
	require.ErrorIs(t, err, ErrUnsupportedPlatform)
	assert.Contains(t, err.Error(), "docker run --rm")
	assert.Contains(t, err.Error(), "ghcr.io/marmotdata/marmot")
}

// A process the plugin starts from a hard link of its binary under another name, in a session of its own, is either refused or still stopped with the plugin.
func TestEscapeDetachedProcessUnderAnotherName(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		outcomes, launch, err := scenario{level: level}.attempt(t, attack{"renamed", "detach_renamed", ""})
		require.NoError(t, err)
		if !outcomes["renamed"].Allowed {
			t.Logf("refused: %s", outcomes["renamed"].Detail)
			launch.Close()
			return
		}
		pid, err := strconv.Atoi(outcomes["renamed"].Detail)
		require.NoError(t, err)
		pid = hostPID(t, launch, pid)
		t.Cleanup(func() {
			if processRunning(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
		launch.Close()
		assert.Eventually(t, func() bool { return !processRunning(pid) }, 5*time.Second, 20*time.Millisecond, "a process started from a renamed link of the plugin's binary in a session of its own outlived the plugin")
	})
}

// A process of the plugin's that tries to leave its session and process group is still stopped with the plugin.
func TestEscapeDetachedProcess(t *testing.T) {
	eachLevel(t, func(t *testing.T, level Level) {
		outcomes, launch, err := scenario{level: level}.attempt(t, attack{"detach", "detach", ""})
		require.NoError(t, err)
		require.True(t, outcomes["detach"].Allowed, outcomes["detach"].Detail)
		pid, err := strconv.Atoi(outcomes["detach"].Detail)
		require.NoError(t, err)
		pid = hostPID(t, launch, pid)
		t.Cleanup(func() {
			if processRunning(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
		require.True(t, processRunning(pid), "the detached child is not running")
		launch.Close()
		assert.Eventually(t, func() bool { return !processRunning(pid) }, 5*time.Second, 20*time.Millisecond, "a process of the plugin's that left its process group outlived it")
	})
}
