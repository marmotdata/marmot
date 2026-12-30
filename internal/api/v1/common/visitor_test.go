package common

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

func TestAVisitorIsWhoeverHasNoAccount(t *testing.T) {
	assert.True(t, IsVisitor(auth.NewUserPrincipal(GetAnonymousUser("user"))))
	assert.True(t, IsVisitor(nil), "nobody is known")
	assert.False(t, IsVisitor(auth.NewUserPrincipal(&user.User{ID: "u-1", Username: "ada"})))
	assert.False(t, IsVisitor(auth.NewOperatorPrincipal()))
	assert.False(t, IsVisitor(auth.NewServiceAccountPrincipal("s-1", "nightly", nil, nil)))
}
