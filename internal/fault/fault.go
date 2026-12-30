// Package fault keeps a panic to the one thing it happened in, where it would otherwise end the whole server: in any goroutine but one that net/http serves a request on.
package fault

import (
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/rs/zerolog/log"
)

// About says in the log what was running, as fields.
type About map[string]any

// Err stands for a panic wherever an error is told or kept. What the panic itself said reaches nobody.
var Err = errors.New("something went wrong inside Marmot")

// Caught, deferred, ends a panic. It logs msg with the stack, once, and then runs each of then, in which a panic is caught as well. Only the runtime's own words for what happened are logged: any other panic can quote a question, a query or a secret, so it is known by its type and its place in the stack.
func Caught(about About, msg string, then ...func()) {
	r := recover()
	if r == nil {
		return
	}
	what := fmt.Sprintf("%T", r)
	if err, ok := r.(runtime.Error); ok {
		what = err.Error()
	}
	log.Error().Fields(map[string]any(about)).Str("panic", what).Str("stack", string(debug.Stack())).Msg(msg)
	for _, f := range then {
		func() {
			defer Caught(about, msg)
			f()
		}()
	}
}

// Try runs f and returns its error, or Err when it panics, which Caught has logged by then.
func Try(about About, msg string, f func() error) (err error) {
	defer Caught(about, msg, func() { err = Err })
	return f()
}
