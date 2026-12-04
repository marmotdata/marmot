package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/notion/notion"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   notion.Meta(),
		Source: &notion.Source{},
	})
}
