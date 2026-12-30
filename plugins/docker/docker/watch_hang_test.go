package docker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A Docker that is stuck can still say its version. A watch that begins then has to end before Marmot takes it to be working, or the pipeline never says that nothing is watched.
func TestAWatchBeginsOnlyWithADockerThatAnswersMoreThanItsVersion(t *testing.T) {
	// settled is watchSettled of internal/pluginserve.
	const settled = 15 * time.Second
	for _, stuck := range []string{"/events", "/containers/json"} {
		t.Run(stuck, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			hangs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, stuck) {
					<-r.Context().Done()
					return
				}
				f.serve(t, w, r)
			}))
			t.Cleanup(hangs.Close)
			raw := f.config()
			raw["host"] = hangs.Listener.Addr().String()
			ended := make(chan error, 1)
			go func() { ended <- (&Source{}).Watch(t.Context(), raw, triggerTrouble, nil, nil) }()
			select {
			case err := <-ended:
				assert.ErrorContains(t, err, "did not answer in time")
			case <-time.After(settled):
				t.Errorf("the watch still runs after %s, so Marmot takes it to be working", settled)
			}
		})
	}
}
