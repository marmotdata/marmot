package pluginserve

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) {
	pgtest.Beside(5)
	os.Exit(pgtest.Main(m))
}
