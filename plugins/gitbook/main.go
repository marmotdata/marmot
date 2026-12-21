package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/gitbook/gitbook"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   gitbook.Meta(),
		Source: &gitbook.Source{},
	})
}
