package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/intercom/intercom"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   intercom.Meta(),
		Source: &intercom.Source{},
	})
}
