package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/iglu/iglu"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   iglu.Meta(),
		Source: &iglu.Source{},
	})
}
