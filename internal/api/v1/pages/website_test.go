package pages

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/user"
)

func TestTheWebsiteThatIsLikelyTheCompanys(t *testing.T) {
	for _, c := range []struct{ root, name, want string }{
		{"https://marmot.example.com", "admin", "example.com"},
		{"https://Data.Example.co.uk:8443/marmot", "ana@other.example", "example.co.uk"},
		{"http://localhost:8080", "ana@example.org", "example.org"},
		{"http://localhost:8080", "ana@mail.example.org", "example.org"},
		{"", "ana@gmail.com", ""},
		{"", "ana@yahoo.co.uk", ""},
		{"", "ana@seznam.cz", ""},
		{"", "ana@foxmail.com", ""},
		{"", "admin", ""},
		{"http://10.0.0.7:8080", "admin", ""},
		{"http://[::1]:8080", "admin", ""},
		{"http://marmot.data.svc.cluster.local", "admin", ""},
		{"http://marmot", "admin", ""},
		{"https://acme-marmot.fly.dev", "admin", ""},
		{"https://acme.github.io", "ana@example.org", "example.org"},
		{"https://acme.marmotdata.io", "ana@example.org", "example.org"},
		{"://", "@", ""},
	} {
		assert.Equal(t, c.want, website(c.root, &user.User{Username: c.name}), "%s, %s", c.root, c.name)
	}
	assert.Empty(t, website("", nil))
}
