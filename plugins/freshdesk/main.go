package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/freshdesk/freshdesk"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   freshdesk.Meta(),
		Source: &freshdesk.Source{},
	})
}
