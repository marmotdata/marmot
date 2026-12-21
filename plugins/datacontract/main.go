package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/datacontract/datacontract"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   datacontract.Meta(),
		Source: &datacontract.Source{},
	})
}
