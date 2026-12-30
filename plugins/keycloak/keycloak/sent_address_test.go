package keycloak

import (
	"testing"

	"github.com/Nerzal/gocloak/v14"
	"github.com/stretchr/testify/assert"
)

func TestRedirectURIsAreSentWithoutSecrets(t *testing.T) {
	b := newBuilder(&Config{})
	uris := []string{"https://app/*", "*", "/callback", "http://localhost:*/x?tenant=a", "https://u:p4ss@h/x", "http://u:p4/ss@h/x"}
	b.addClient("shop", &gocloak.Client{RedirectURIs: uris}, "mrn")
	assert.Equal(t, []string{"*", "/callback", "http://localhost:*/x?tenant=a", "https://app/*", "https://h/x"}, b.result.Assets[0].Metadata["redirect_uris"])
}
