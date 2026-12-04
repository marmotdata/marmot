package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/atlassian/atlassian"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   atlassian.Meta(),
		Source: &atlassian.Source{},
	})
}
