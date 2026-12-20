package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/keycloak/keycloak"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   keycloak.Meta(),
		Source: &keycloak.Source{},
	})
}
