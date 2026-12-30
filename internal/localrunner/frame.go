package localrunner

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	frameVersion = 6
	// maxFrame bounds what the child reads into memory. Pipelines' configs are a few kilobytes each.
	maxFrame = 16 << 20
)

// frame is everything the child is told, once, over the pipe that is its standard input. It holds the child's credential and the pipelines' decrypted configs, so it is never put in arguments, the environment, a log or a file. On Linux sandbox.HideMemory keeps plugins, which run as the same user, from reading it out of either process.
type frame struct {
	Version int    `json:"version"`
	APIKey  string `json:"api_key"`
	// EnrolURL is the server's loopback endpoint and EnrolCertSHA256 the hash of the only certificate the child accepts from it.
	EnrolURL        string `json:"enrol_url"`
	EnrolCertSHA256 []byte `json:"enrol_cert_sha256"`
	// IdentityURL is where, on the same endpoint, the child asks for a token during a call to a pipeline that signs in with Marmot's identity.
	IdentityURL string `json:"identity_url"`
	// ConnectionURL is the same for a pipeline that signs in through a connection.
	ConnectionURL string `json:"connection_url"`
	// CAFingerprints are the serving CAs the child's first enrolment must include one of.
	CAFingerprints   []string   `json:"ca_fingerprints"`
	PolicyFile       string     `json:"policy_file"`
	Tier3Approvals   int        `json:"tier3_approvals"`
	Audit            auditFrame `json:"audit"`
	AllowedFilePaths []string   `json:"allowed_file_paths"`
	DeniedFilePaths  []string   `json:"denied_file_paths"`
	// PluginsDir and PluginCacheDir are the server's. The child is not handed the MARMOT_ variables that set them.
	PluginsDir     string `json:"plugins_dir"`
	PluginCacheDir string `json:"plugin_cache_dir"`
	LogLevel       string `json:"log_level"`
	// BindingKey hashes the pipelines' configs, so the child can tell whether a tool was planned against the ones it holds.
	BindingKey []byte     `json:"binding_key"`
	Pipelines  []pipeline `json:"pipelines"`
}

// auditFrame is the file the child writes its audit log to and what comes before it.
type auditFrame struct {
	Path     string `json:"path"`
	PrevFile string `json:"prev_file"`
	PrevHead string `json:"prev_head"`
	// SpentIn are earlier files on this disk that may hold approvals not yet expired.
	SpentIn []string `json:"spent_in"`
	// ApprovedAfter refuses approvals given before then, when an earlier file that could show they were used is damaged, gone or on another machine.
	ApprovedAfter time.Time `json:"approved_after"`
}

// pipeline is one pipeline the child serves.
type pipeline struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// FormerNames are the other names it has had since something was switched on.
	FormerNames  []string                         `json:"former_names,omitempty"`
	PluginID     string                           `json:"plugin_id"`
	PluginPath   string                           `json:"plugin_path"`
	PluginSHA256 []byte                           `json:"plugin_sha256"`
	Config       map[string]any                   `json:"config"`
	Tools        []string                         `json:"tools"`
	Triggers     map[string]pipelinetools.Trigger `json:"triggers"`

	// connected is the pipeline's settings with its connection, for the server alone. Config has a digest in place of it.
	connected map[string]any
}

// redactor takes the pipelines' credentials out of a text.
func (f *frame) redactor() func(string) string {
	sources := make([]pluginserve.LocalSource, 0, len(f.Pipelines))
	for _, p := range f.Pipelines {
		sources = append(sources, pluginserve.LocalSource{PluginID: p.PluginID, Config: p.Config})
	}
	return pluginserve.Redactor(sources...)
}

func writeFrame(w io.Writer, f *frame) error {
	data, err := json.Marshal(f) //nolint:gosec // G117: the key is meant to be in the frame, which goes down a pipe only the child reads
	if err != nil {
		return errors.New("encoding what the local runner is told")
	}
	if len(data) > maxFrame {
		return fmt.Errorf("the pipelines with tools on have %d MB of settings between them, more than the local runner takes", len(data)>>20)
	}
	if err := binary.Write(w, binary.BigEndian, uint32(len(data))); err != nil { //nolint:gosec // G115: bounded by maxFrame
		return err
	}
	_, err = w.Write(data)
	return err
}

func readFrame(r io.Reader) (*frame, error) {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return nil, fmt.Errorf("reading from Marmot: %w", err)
	}
	if size > maxFrame {
		return nil, errors.New("what Marmot sent is too long")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("reading from Marmot: %w", err)
	}
	var f frame
	// The decoder's error is not wrapped, since it can quote what it read.
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errors.New("what Marmot sent does not decode")
	}
	if f.Version != frameVersion {
		return nil, fmt.Errorf("this runner speaks version %d and Marmot version %d", frameVersion, f.Version)
	}
	return &f, nil
}

// report is one line the child writes to its standard output for the server.
type report struct {
	Event string `json:"event"`
	// Head and Lines are the audit file's, on an audit event. Lines counts those written since the child started.
	Head  string `json:"head,omitempty"`
	Lines int64  `json:"lines,omitempty"`
	// Pipeline and Message are set on a problem, and Message on a faulty policy or a failure. A watch has a Trigger too, and no Message once it works.
	Pipeline string `json:"pipeline,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	Message  string `json:"message,omitempty"`
}

const (
	reportConnected     = "connected"
	reportDisconnected  = "disconnected"
	reportAudit         = "audit"
	reportProblem       = "problem"
	reportWatch         = "watch"
	reportPolicyInvalid = "policy_invalid"
	reportFailed        = "failed"
)
