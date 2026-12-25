package tablefacts

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A test here runs beside the others unless it is about time: those run first, one by one, with the machine to themselves.
func TestMain(m *testing.M) {
	pgtest.Beside(8)
	os.Exit(pgtest.Main(m))
}
