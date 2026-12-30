package agent

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// A model's server may quote what it was sent in its error, and no log may repeat the data.
func TestLeaksTheLogDoesNotRepeatWhatAModelsServerSaid(t *testing.T) {
	const canary = "canary-jane@corp.example"
	was := log.Logger
	defer func() { log.Logger = was }()
	var out bytes.Buffer
	log.Logger = zerolog.New(&out)
	r := &run{cfg: Config{TaskName: "watch"}}
	for name, err := range map[string]error{
		"any failure": errors.New("status 400: cannot read \"" + canary + "\""),
		"busy":        errors.Join(llm.ErrRateLimited, errors.New("status 429: "+canary)),
	} {
		out.Reset()
		f := r.notAnswered(err)
		if strings.Contains(f.Message, canary) {
			t.Errorf("%s: the message repeats it: %s", name, f.Message)
		}
		if strings.Contains(out.String(), canary) {
			t.Errorf("%s: the log repeats it: %s", name, out.String())
		}
	}
}
