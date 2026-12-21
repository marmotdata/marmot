package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/mattermost/mattermost"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   mattermost.Meta(),
		Source: &mattermost.Source{},
	})
}
