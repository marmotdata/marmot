package install

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	aStatement     = regexp.MustCompile(`\b(SELECT|FROM|WHERE|AND|COALESCE)\b`)
	aCall          = regexp.MustCompile(`(^|[^\w.$"])([a-zA-Z_]\w*)\(`)
	aText          = regexp.MustCompile(`'(?:[^']|'')*'|--[^\n]*`)
	outsideCatalog = regexp.MustCompile(`^\S*(pool|conn)\.Query(Row)?\(`)
	// notCalls are the words of SQL and the types that a bracket may follow, and what Marmot's own statements call the tables they make. The last one is in a help text.
	notCalls = strings.Fields("ALL AND ANY ARRAY AS CASE CAST COALESCE EXISTS EXTRACT FILTER FROM IN NOT NULLIF ON OR OVER ROWS SELECT TRIM UNION USING VALUES WHERE cols greatest k pos pgaadauth_create_principal")
	// ofRedshift are functions without arguments, which Redshift looks for among its own first, and DATEADD, whose first argument only its own can take. Its Data API gives each statement a session of its own.
	ofRedshift = []string{"current_database", "DATEADD", "GETDATE", "pg_get_late_binding_view_cols"}
)

// TestDeclarationsNameTheSchemaOfFunctions holds the plugins for PostgreSQL and its relatives to R-PLUGIN-9. PostgreSQL's operators can't be named so, which is why its plugins read the catalog through readCatalog.
func TestDeclarationsNameTheSchemaOfFunctions(t *testing.T) {
	for _, plugin := range []string{"postgresql", "timescale", "cockroachdb", "redshift", "risingwave"} {
		sources, err := filepath.Glob(filepath.Join("..", "..", "..", "plugins", plugin, plugin, "*.go"))
		require.NoError(t, err)
		require.NotEmpty(t, sources)
		statements := 0
		for _, source := range sources {
			if strings.HasSuffix(source, "_test.go") {
				continue
			}
			data, err := os.ReadFile(source)
			require.NoError(t, err)
			files := token.NewFileSet()
			parsed, err := parser.ParseFile(files, source, data, 0)
			require.NoError(t, err)
			ast.Inspect(parsed, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && slices.Contains([]string{"postgresql", "timescale"}, plugin) {
					written := string(data[call.Pos()-parsed.FileStart : call.End()-parsed.FileStart])
					// A preview's SELECT * runs nothing but what the table or view itself does
					if outsideCatalog.MatchString(written) && !strings.HasSuffix(written, "(fetchCtx, query)") {
						assert.Fail(t, "a statement that readCatalog does not run", "%s", files.Position(call.Pos()))
					}
				}
				text, ok := n.(*ast.BasicLit)
				if !ok || text.Kind != token.STRING {
					return true
				}
				statement, err := strconv.Unquote(text.Value)
				if err != nil || !aStatement.MatchString(statement) {
					return true
				}
				statements++
				for _, m := range aCall.FindAllStringSubmatch(aText.ReplaceAllString(statement, "''"), -1) {
					if !slices.Contains(notCalls, m[2]) && (plugin != "redshift" || !slices.Contains(ofRedshift, m[2])) {
						assert.Fail(t, "a function without its schema", "%s: %s", files.Position(text.Pos()), m[2])
					}
				}
				return true
			})
		}
		assert.NotZero(t, statements, plugin)
	}
}
