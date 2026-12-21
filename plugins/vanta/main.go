package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/vanta/vanta"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   vanta.Meta(),
		Source: &vanta.Source{},
	})
}
