package glossary

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/user"
)

type oneTerm struct{ glossary.Service }

func byAda() *glossary.GlossaryTerm {
	id, name := "u-ada", "Ada"
	return &glossary.GlossaryTerm{ID: "t", Name: "Shade", CreatedBy: &id, CreatedByName: &name, Owners: []glossary.Owner{{ID: "u-bo", Name: "Bo", Type: "user"}}}
}

func (oneTerm) List(context.Context, int, int) (*glossary.ListResult, error) {
	return &glossary.ListResult{Terms: []*glossary.GlossaryTerm{byAda()}, Total: 1}, nil
}
func (oneTerm) GetChildren(context.Context, string) ([]*glossary.GlossaryTerm, error) {
	return []*glossary.GlossaryTerm{byAda()}, nil
}
func (oneTerm) GetAncestors(context.Context, string) ([]*glossary.GlossaryTerm, error) {
	return []*glossary.GlossaryTerm{byAda()}, nil
}

func TestAVisitorSeesTheOwnersOfATermAndNotWhoCreatedIt(t *testing.T) {
	h := &Handler{glossaryService: oneTerm{}}
	for path, handle := range map[string]http.HandlerFunc{"/api/v1/glossary/list": h.listTerms, "/api/v1/glossary/children/t": h.getChildren, "/api/v1/glossary/ancestors/t": h.getAncestors} {
		ask := func(p auth.Principal) string {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			handle(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p)))
			require.Equal(t, http.StatusOK, rec.Code)
			return rec.Body.String()
		}
		assert.Contains(t, ask(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"})), `"created_by_name":"Ada"`, path)
		visitor := ask(auth.NewUserPrincipal(&user.User{Username: "anonymous"}))
		assert.Contains(t, visitor, `"Bo"`, path)
		assert.NotContains(t, visitor, "Ada", path)
		assert.NotContains(t, visitor, "u-ada", path)
	}
}
