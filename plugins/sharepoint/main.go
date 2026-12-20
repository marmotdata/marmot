package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/sharepoint/sharepoint"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   sharepoint.Meta(),
		Source: &sharepoint.Source{},
	})
}
