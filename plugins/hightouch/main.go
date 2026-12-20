package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/hightouch/hightouch"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   hightouch.Meta(),
		Source: &hightouch.Source{},
	})
}
