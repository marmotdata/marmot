package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/lightdash/lightdash"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   lightdash.Meta(),
		Source: &lightdash.Source{},
	})
}
