package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/servicenow/servicenow"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   servicenow.Meta(),
		Source: &servicenow.Source{},
	})
}
