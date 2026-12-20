package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/okta/okta"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   okta.Meta(),
		Source: &okta.Source{},
	})
}
