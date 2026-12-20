package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/ldap/ldap"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   ldap.Meta(),
		Source: &ldap.Source{},
	})
}
