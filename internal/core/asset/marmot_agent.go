package asset

import (
	"strings"

	"github.com/google/uuid"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// MarmotAgentKey is the metadata key that marks the asset standing for an agent Marmot itself runs, and holds that agent's id. Agents that run elsewhere and report in never carry it.
const MarmotAgentKey = "marmot_agent_id"

const marmotAgentPrefix = "agent-"

// MarmotAgentMRN is the MRN of the asset that stands for the agent with this id. It is made from the id, so renaming the agent keeps it.
func MarmotAgentMRN(agentID string) string {
	return mrn.New("Agent", "Marmot", marmotAgentPrefix+agentID)
}

// MarmotAgentIDOf returns the id of the agent an MRN stands for, or empty when it is not the asset of an agent Marmot runs.
func MarmotAgentIDOf(m string) string {
	parts := PartsOf(m)
	if parts == nil || !strings.HasPrefix(parts.Name, marmotAgentPrefix) {
		return ""
	}
	id := strings.TrimPrefix(parts.Name, marmotAgentPrefix)
	if _, err := uuid.Parse(id); err != nil || MarmotAgentMRN(id) != m {
		return ""
	}
	return id
}

// MarmotAgentID returns the id of the agent a stands for, or empty when it is any other asset. The MRN is asked first, since anyone who may edit assets can change metadata.
func MarmotAgentID(a *Asset) string {
	if a == nil {
		return ""
	}
	if a.MRN != nil {
		if id := MarmotAgentIDOf(*a.MRN); id != "" {
			return id
		}
	}
	id, _ := a.Metadata[MarmotAgentKey].(string)
	return id
}
