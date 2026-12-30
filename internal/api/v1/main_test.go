package v1

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The tests here run one after another: how a request is authenticated is set for the whole process by the server made last.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	os.Exit(pgtest.Main(m))
}
