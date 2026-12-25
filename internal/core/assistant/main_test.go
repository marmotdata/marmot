package assistant

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A test with a harness has a database of its own and runs beside the others. The rest need no database and run first, one by one.
func TestMain(m *testing.M) {
	pgtest.Beside(8)
	os.Exit(pgtest.Main(m))
}
