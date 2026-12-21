package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/trello/trello"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   trello.Meta(),
		Source: &trello.Source{},
	})
}
