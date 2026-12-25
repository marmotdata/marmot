package runs

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A test here runs beside the others unless it registers a plugin, starts a scheduler or changes something the package shares: those run first, one by one.
func TestMain(m *testing.M) {
	pgtest.Beside(8)
	os.Exit(pgtest.Main(m))
}
