package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/zendesk/zendesk"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   zendesk.Meta(),
		Source: &zendesk.Source{},
	})
}
