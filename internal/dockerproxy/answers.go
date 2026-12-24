package dockerproxy

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	maxJSON  = 8 << 20
	maxLogs  = 4 << 20
	maxEvent = 1 << 20
)

var errAnswer = errors.New("Docker's answer cannot be read, so it is not passed on") //nolint:staticcheck // a sentence for the caller that starts with a name

// answer passes on what Docker said to an allowed call. An error means nothing has been written yet.
type answer func(level Level, w http.ResponseWriter, res *http.Response) error

// only passes on the fields of T and nothing else.
func only[T any](level Level, w http.ResponseWriter, res *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(res.Body, maxJSON+1))
	if err != nil || len(body) > maxJSON {
		return errAnswer
	}
	var kept T
	if json.Unmarshal(body, &kept) != nil {
		return errAnswer
	}
	if c, ok := any(&kept).(interface{ clean() }); ok {
		c.clean()
	}
	if level == LevelCatalog {
		hideLabels(&kept)
	}
	return writeJSON(w, res.StatusCode, kept)
}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	out, err := json.Marshal(v)
	if err != nil {
		return errAnswer
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
	return nil
}

func done(_ Level, w http.ResponseWriter, res *http.Response) error {
	w.WriteHeader(res.StatusCode)
	return nil
}

func logs(_ Level, w http.ResponseWriter, res *http.Response) error {
	// Docker names the framing of the stream here, and a client cannot split stdout from stderr without it.
	kind := res.Header.Get("Content-Type")
	if !strings.HasPrefix(kind, "application/vnd.docker.") {
		kind = "application/octet-stream"
	}
	w.Header().Set("Content-Type", kind)
	_, _ = io.Copy(w, io.LimitReader(res.Body, maxLogs))
	return nil
}

func events(level Level, w http.ResponseWriter, res *http.Response) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out, flush := json.NewEncoder(w), http.NewResponseController(w).Flush
	if flush() != nil {
		return nil
	}
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(nil, maxEvent)
	for lines.Scan() {
		var e event
		if json.Unmarshal(lines.Bytes(), &e) != nil {
			return nil
		}
		// The action of these events holds the whole command that somebody ran in a container.
		if strings.HasPrefix(e.Action, "exec_") {
			continue
		}
		if level == LevelCatalog {
			hideAttributes(e.Actor.Attributes)
		}
		if out.Encode(e) != nil || flush() != nil {
			return nil
		}
	}
	return nil
}
