package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/slack/slack"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   slack.Meta(),
		Source: &slack.Source{},
	})
}
