package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/dropbox/dropbox"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   dropbox.Meta(),
		Source: &dropbox.Source{},
	})
}
