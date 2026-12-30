package pluginserve

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"google.golang.org/grpc/status"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// Binding ties a tool to one of Marmot's own pipelines and the settings it was planned against, since a pipeline's name can be given to another and its settings edited in place. It travels in the signed query and is covered by the approval's digest. The local runner compares it with what it was started with. A runner outside Marmot owns its settings, so nothing sent to one is bound.
type Binding struct {
	PipelineID string
	// ConfigHash is keyed, since the settings hold credentials someone could otherwise guess at. It still belongs in no log or answer.
	ConfigHash []byte `json:"-"`
}

const (
	// pipelineChanged and runnerBehind are what the local runner answers when a request is bound to other settings than its own.
	pipelineChanged = "this pipeline has changed since the change was approved; plan it again"
	runnerBehind    = "this pipeline's settings have just changed; try again in a moment"
)

// NewBinding hashes a pipeline's decrypted settings with HMAC-SHA256 under key: the pipeline's id, its plugin and its settings as JSON with sorted keys, the first two each as a big-endian uint32 length and its bytes. Encrypting the same settings again or writing their keys in another order changes nothing.
func NewBinding(key []byte, pipelineID, pluginID string, config map[string]any) (*Binding, error) {
	if len(key) < sha256.Size || pipelineID == "" {
		return nil, errors.New("a pipeline's settings need its id and a key to be hashed")
	}
	if config == nil {
		config = map[string]any{}
	}
	data, err := json.Marshal(config)
	if err != nil {
		// The encoder's error can quote a value.
		return nil, errors.New("the pipeline's settings do not encode")
	}
	h := hmac.New(sha256.New, key)
	for _, field := range []string{pipelineID, pluginID} {
		_ = binary.Write(h, binary.BigEndian, uint32(len(field))) //nolint:gosec // G115: an id and a plugin's name
		h.Write([]byte(field))
	}
	h.Write(data)
	return &Binding{PipelineID: pipelineID, ConfigHash: h.Sum(nil)}, nil
}

// Equal reports whether both name the same pipeline with the same settings, or both are nil.
func (b *Binding) Equal(o *Binding) bool {
	if b == nil || o == nil {
		return b == nil && o == nil
	}
	return b.PipelineID == o.PipelineID && hmac.Equal(b.ConfigHash, o.ConfigHash)
}

// check refuses half a binding, which would read as one that says less than it does.
func (b *Binding) check() error {
	if b != nil && (b.PipelineID == "" || len(b.ConfigHash) != sha256.Size) {
		return errors.New("a tool is bound to a pipeline's id and settings or to neither")
	}
	return nil
}

// boundRequest is a Query or a ForwardedQuery.
type boundRequest interface {
	GetPipelineId() string
	GetConfigHash() []byte
}

var _, _ boundRequest = (*pb.Query)(nil), (*pb.ForwardedQuery)(nil)

// bindingOf reads the binding a request carries, nil for none.
func bindingOf(q boundRequest) *Binding {
	if q.GetPipelineId() == "" && len(q.GetConfigHash()) == 0 {
		return nil
	}
	return &Binding{PipelineID: q.GetPipelineId(), ConfigHash: q.GetConfigHash()}
}

// checkBinding refuses a request bound to anything but exactly what src was started with. A local source refuses one with no binding and a runner outside Marmot one that has any.
func (src LocalSource) checkBinding(q *pb.Query, execute bool) *toolRefusal {
	if src.Binding.Equal(bindingOf(q)) {
		return nil
	}
	if execute && q.Precondition != "" {
		return &toolRefusal{reason: pipelineChanged}
	}
	return &toolRefusal{reason: runnerBehind}
}

// IsPipelineChanged reports whether err is the local runner refusing a tool because the pipeline is not what the tool was planned against, or not yet what it was started with. Nothing ran.
func IsPipelineChanged(err error) bool {
	msg := status.Convert(err).Message()
	return strings.HasSuffix(msg, pipelineChanged) || strings.HasSuffix(msg, runnerBehind)
}

// writeTo adds the binding to an approval's digest after everything else, each field as a big-endian uint32 length and its bytes. Without one it adds nothing, so the digest is what it was before bindings.
func (b *Binding) writeTo(h io.Writer) {
	if b == nil {
		return
	}
	for _, field := range [][]byte{[]byte(b.PipelineID), b.ConfigHash} {
		_ = binary.Write(h, binary.BigEndian, uint32(len(field))) //nolint:gosec // G115: an id and a hash
		_, _ = h.Write(field)
	}
}
