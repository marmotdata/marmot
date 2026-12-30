//go:build linux

package actions_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// TestMain lets the test binary stand in for Marmot's, which the server starts again as its local runner.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "ingest" && os.Args[2] == localrunner.CommandName {
		if err := localrunner.Serve(func() (localrunner.ToolHost, pluginserve.Querier, func()) {
			instances := plugin.NewInstanceManager(time.Minute)
			return plugin.NewToolHost(instances), instances, instances.Stop
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
