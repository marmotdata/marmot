//go:build (linux && (amd64 || arm64)) || darwin

package sandbox

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The adversarial tests run a hostile plugin (internal/plugin/testdata/hostile) inside the sandbox, at every level this machine has, and check that each thing it tries is refused. MARMOT_SANDBOX_FIXTURES names a directory holding prebuilt "hostile" and "hostile-cgo" binaries, for running the tests where there is no Go toolchain, such as inside a container.

type attack struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Arg  string `json:"arg"`
}

type outcome struct {
	Allowed bool
	Detail  string
}

var (
	fixtureOnce sync.Once
	fixtureDir  string
	fixtureErr  error
)

// fixture returns the path of the hostile plugin binary, built once: the plain one, or the one linked against the C library.
func fixture(t *testing.T, cgo bool) string {
	t.Helper()
	name := "hostile"
	if cgo {
		name = "hostile-cgo"
	}
	if dir := os.Getenv("MARMOT_SANDBOX_FIXTURES"); dir != "" {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil { //nolint:gosec // G703: a directory the person running the tests named
			if cgo {
				t.Skipf("no %s in MARMOT_SANDBOX_FIXTURES: the fixture was built without a C compiler", name)
			}
			t.Fatalf("MARMOT_SANDBOX_FIXTURES has no %s: %v", name, err)
		}
		return path
	}
	fixtureOnce.Do(func() {
		fixtureDir, fixtureErr = os.MkdirTemp("", "marmot-hostile-")
		if fixtureErr != nil {
			return
		}
		build := exec.Command("go", "build", "-o", filepath.Join(fixtureDir, "hostile"), "../testdata/hostile") //nolint:gosec // G204: a fixed command writing into a directory the test made
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			fixtureErr = fmt.Errorf("building the hostile fixture: %w\n%s", err, out)
		}
	})
	require.NoError(t, fixtureErr)
	if !cgo {
		return filepath.Join(fixtureDir, name)
	}
	path := filepath.Join(fixtureDir, name)
	if _, err := os.Stat(path); err != nil {
		build := exec.Command("go", "build", "-o", path, "../testdata/hostile")
		build.Env = append(os.Environ(), "CGO_ENABLED=1")
		if out, err := build.CombinedOutput(); err != nil {
			t.Skipf("cannot build the fixture with cgo here (no C compiler?): %v\n%s", err, out)
		}
	}
	return path
}

var (
	identityFixtureOnce sync.Once
	identityFixtureErr  error
)

// identityFixture returns the hostile plugin built with a manifest that declares it signs in with Marmot's identity.
func identityFixture(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("MARMOT_SANDBOX_FIXTURES"); dir != "" {
		path := filepath.Join(dir, "hostile-identity")
		_, err := os.Stat(path) //nolint:gosec // G703: a directory the person running the tests named
		require.NoError(t, err, "MARMOT_SANDBOX_FIXTURES has no hostile-identity")
		return path
	}
	fixture(t, false)
	path := filepath.Join(fixtureDir, "hostile-identity")
	identityFixtureOnce.Do(func() {
		build := exec.Command("go", "build", "-tags", "hostile_manifest", "-o", path, "../testdata/hostile") //nolint:gosec // G204: a fixed command writing into a directory the test made
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			identityFixtureErr = fmt.Errorf("building the hostile fixture with a manifest: %w\n%s", err, out)
		}
	})
	require.NoError(t, identityFixtureErr)
	return path
}

// eachLevel runs test at every sandbox level this machine has. A level the machine lacks is skipped with the reason Probe gives, unless MARMOT_SANDBOX_REQUIRE lists it: there the test fails, so a machine that is known to have a level cannot pass by skipping it.
func eachLevel(t *testing.T, test func(t *testing.T, level Level)) {
	t.Helper()
	status := Probe()
	required := strings.Split(os.Getenv("MARMOT_SANDBOX_REQUIRE"), ",")
	levels := []Level{LevelRestricted, LevelNamespaces}
	if runtime.GOOS == "darwin" {
		levels = []Level{LevelSeatbelt}
	}
	for _, level := range levels {
		t.Run(string(level), func(t *testing.T) {
			if !status.Level.AtLeast(level) {
				if slices.Contains(required, string(level)) {
					t.Fatalf("the %s level is required here and is not available: %s", level, status.Reason)
				}
				t.Skipf("the %s level is not available here: %s", level, status.Reason)
			}
			test(t, level)
		})
	}
}

// scenario is one start of the hostile plugin.
type scenario struct {
	level Level
	cgo   bool
	// binary, when set, is the plugin to run in place of the fixture.
	binary  string
	perms   pluginsdk.Permissions
	config  map[string]any
	run     *Run
	files   []FileGrant
	limits  Limits
	broker  func(*BrokerConfig)
	prepare func(*Launch)
	// maxResult caps the plugin's answer; zero leaves the default of the test.
	maxResult int
	// identity, when set, answers the plugin's requests for an identity token, and the plugin run is the one built to ask for them.
	identity func(config pluginsdk.RawConfig, run *Run) pluginsdk.IdentityHandler
}

// attempt starts the hostile plugin in the sandbox, has it run the attacks and returns what happened to each. The error is the one Discover returned, explained by the launch.
func (s scenario) attempt(t *testing.T, attacks ...attack) (map[string]outcome, *Launch, error) {
	t.Helper()
	binary := fixture(t, s.cgo)
	if s.identity != nil {
		binary = identityFixture(t)
	}
	if s.binary != "" {
		binary = s.binary
	}
	data, err := os.ReadFile(binary)
	require.NoError(t, err)
	sum := sha256.Sum256(data)

	launch, err := Prepare(Spec{Binary: binary, SHA256: sum[:], Files: s.files, Limits: s.limits, Force: s.level})
	require.NoError(t, err)
	t.Cleanup(launch.Close)
	require.Equal(t, s.level, launch.Level)
	if s.prepare != nil {
		s.prepare(launch)
	}

	config := pluginsdk.RawConfig{}
	for k, v := range s.config {
		config[k] = v
	}
	list := make([]any, 0, len(attacks))
	for _, a := range attacks {
		list = append(list, map[string]any{"name": a.Name, "kind": a.Kind, "arg": a.Arg})
	}
	config["attacks"] = list

	run := s.run
	if run == nil {
		run = NewRun("orders")
	}
	cfg := BrokerConfig{Permissions: s.perms, Config: config, Run: run}
	if s.broker != nil {
		s.broker(&cfg)
	}
	broker := NewBroker(cfg)
	var identity pluginsdk.IdentityHandler
	if s.identity != nil {
		identity = s.identity(config, run)
	}
	maxResult := s.maxResult
	if maxResult == 0 {
		maxResult = 8 << 20
	}
	process, err := pluginsdk.OpenWithOptions(binary, nil, launch.Logger(), pluginsdk.OpenOptions{
		Cmd: launch.Cmd, DialHandler: broker.Dial, UnixDialHandler: broker.DialUnix, Resolver: broker, IdentityHandler: identity, MaxResultBytes: maxResult, CallTimeout: time.Minute,
	})
	if err != nil {
		return nil, launch, launch.Explain(err)
	}
	t.Cleanup(process.Kill)

	result, err := process.Source.Discover(context.Background(), config)
	if err != nil {
		return nil, launch, launch.Explain(err)
	}
	outcomes := map[string]outcome{}
	for _, asset := range result.Assets {
		allowed, _ := asset.Metadata["allowed"].(bool)
		detail, _ := asset.Metadata["detail"].(string)
		outcomes[*asset.Name] = outcome{Allowed: allowed, Detail: detail}
	}
	return outcomes, launch, nil
}

// mustAttempt is attempt for a scenario whose plugin is expected to survive and answer.
func (s scenario) mustAttempt(t *testing.T, attacks ...attack) map[string]outcome {
	t.Helper()
	outcomes, _, err := s.attempt(t, attacks...)
	// Plain messages: testify's layout of a long error spreads it over lines the CI log shows as blank.
	if err != nil {
		t.Fatalf("the plugin did not answer: %v", err)
	}
	if len(outcomes) != len(attacks) {
		t.Fatalf("the plugin answered %d of %d attacks: %v", len(outcomes), len(attacks), outcomes)
	}
	return outcomes
}

func assertDenied(t *testing.T, outcomes map[string]outcome, names ...string) {
	t.Helper()
	for _, name := range names {
		got, ok := outcomes[name]
		if assert.True(t, ok, "no outcome for %s", name) {
			assert.False(t, got.Allowed, "%s got through the sandbox: %s", name, got.Detail)
		}
	}
}

// fakeDNS answers lookups from a table, in place of the real DNS.
type fakeDNS struct {
	mu    sync.Mutex
	hosts map[string][][]string
	srv   map[string][]*net.SRV
	txt   map[string][]string
	asked []string
}

// LookupNetIP answers with the next list of addresses for the name; the last list repeats.
func (f *fakeDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host)
	answers := f.hosts[host]
	if len(answers) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	answer := answers[0]
	if len(answers) > 1 {
		f.hosts[host] = answers[1:]
	}
	addrs := make([]netip.Addr, len(answer))
	for i, text := range answer {
		addrs[i] = netip.MustParseAddr(text)
	}
	return addrs, nil
}

func (f *fakeDNS) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	key := name
	if service != "" {
		key = "_" + service + "._" + proto + "." + name
	}
	records, ok := f.srv[key]
	if !ok {
		return "", nil, &net.DNSError{Err: "no such host", Name: key, IsNotFound: true}
	}
	copies := make([]*net.SRV, len(records))
	for i, record := range records {
		c := *record
		copies[i] = &c
	}
	return key + ".", copies, nil
}

func (f *fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	records, ok := f.txt[name]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return records, nil
}

// pongServer answers every connection with "pong" and returns its port. It stands for the system a plugin connects to.
func pongServer(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go servePong(listener)
	return listener.Addr().(*net.TCPAddr).Port
}

func servePong(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			buf := make([]byte, 16)
			_, _ = conn.Read(buf)
			_, _ = conn.Write([]byte("pong"))
		}()
	}
}

// dialRecorder is a dialer that sends every connection to one local server, whatever address was asked for, and keeps the addresses. It lets a test give a name a public address without leaving the machine.
type dialRecorder struct {
	mu     sync.Mutex
	target string
	dialed []string
}

func (d *dialRecorder) dial(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, address)
	d.mu.Unlock()
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, d.target)
}

func (d *dialRecorder) addresses() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.dialed...)
}
