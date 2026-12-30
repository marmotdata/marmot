package localrunner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// pluginDir is where the tests built their plugin, if they did.
var pluginDir string

// TestMain lets the test binary stand in for Marmot: started like the local runner it is one, and started as holdRunner it is a server that can be killed.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) == 3 && os.Args[1] == "ingest" && os.Args[2] == CommandName:
		if err := Serve(func() (ToolHost, pluginserve.Querier, func()) {
			instances := plugin.NewInstanceManager(time.Minute)
			return plugin.NewToolHost(instances), instances, instances.Stop
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case len(os.Args) == 2 && os.Args[1] == showSettings:
		showItsSettings()
		os.Exit(0)
	case len(os.Args) == 2 && os.Args[1] == holdRunner:
		holdARunner()
	}
	pgtest.Beside(5)
	code := pgtest.Main(m)
	if pluginDir != "" {
		_ = os.RemoveAll(pluginDir)
	}
	os.Exit(code)
}

// showSettings has this binary read a frame as the runner does and print what it then goes by.
const showSettings = "show-settings"

// holdRunner has this binary read a frame as JSON from its standard input, start a runner on it, say its pid and wait to be killed.
const holdRunner = "hold-runner"

func holdARunner() {
	line, err := bufio.NewReaderSize(os.Stdin, maxFrame).ReadBytes('\n')
	if err != nil {
		os.Exit(2)
	}
	var f frame
	if err := json.Unmarshal(line, &f); err != nil {
		os.Exit(2)
	}
	c, err := startProcess(testCommand, &mintedTokens{})(&f, func(rep report) {
		if rep.Event == reportConnected {
			fmt.Println("connected")
		}
	})
	if err != nil {
		os.Exit(2)
	}
	fmt.Println(c.(*process).cmd.Process.Pid)
	select {}
}

func testCommand() (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(self, "ingest", CommandName), nil
}

type settings struct {
	Plugins, Cache string
	Proxy          string
	Env            []string
	FileAllowed    map[string]bool
}

func settingsHere(paths []string) settings {
	s := settings{FileAllowed: map[string]bool{}, Env: plugin.EnvForPlugins(os.Environ())}
	s.Plugins, _ = filepath.Abs(plugin.PluginsDir())
	s.Cache, _ = filepath.Abs(plugin.CacheDir())
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
		s.Proxy = u.String()
	}
	for _, path := range paths {
		s.FileAllowed[path] = plugin.CheckConfigFiles("faketools", map[string]any{"state_file": path}) == nil
	}
	return s
}

func showItsSettings() {
	f, err := readFrame(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f.applySettings()
	_ = plugin.LoadPinnedBinary(f.Pipelines[0].PluginID, plugin.Binary{Path: f.Pipelines[0].PluginPath, SHA256: f.Pipelines[0].PluginSHA256})
	_ = json.NewEncoder(os.Stdout).Encode(settingsHere(strings.Split(os.Getenv("SHOW_PATHS"), ":")))
}
