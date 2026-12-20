package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/mediawiki/mediawiki"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   mediawiki.Meta(),
		Source: &mediawiki.Source{},
	})
}
