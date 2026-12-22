package localrunner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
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
	case len(os.Args) == 2 && os.Args[1] == holdRunner:
		holdARunner()
	}
	code := m.Run()
	if pluginDir != "" {
		_ = os.RemoveAll(pluginDir)
	}
	os.Exit(code)
}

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
	c, err := startProcess(testCommand)(&f, func(rep report) {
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
