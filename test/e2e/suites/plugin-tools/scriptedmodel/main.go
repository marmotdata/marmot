//go:build e2e

// Command scriptedmodel runs fakes/model outside a test, for a Marmot in a container, which cannot reach a model on the machine the test runs on. Its first argument is the model's name and its second the calls it makes, one for each request, as a JSON list of model.Call. It prints the address to connect to.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
)

// tb is the little of a test the fake asks for. A request that is not in the script ends the program, so Marmot's run fails.
type tb struct{ testing.TB }

func (tb) Helper()        {}
func (tb) Cleanup(func()) {}
func (tb) Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func main() {
	var calls []model.Call
	if err := json.Unmarshal([]byte(os.Args[2]), &calls); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s := model.Start(tb{})
	for _, c := range calls {
		s.Model(os.Args[1]).Script(model.Use(c.Tool, c.Input))
	}
	fmt.Println(s.URL)
	select {}
}
