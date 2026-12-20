package azuredatafactory

import (
	"encoding/json"
	"strings"
)

// The shapes below follow the Microsoft.DataFactory 2018-06-01 REST API (azure-rest-api-specs, specification/datafactory). Only the fields the plugin reads are declared.

type factory struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Location   string            `json:"location"`
	Tags       map[string]string `json:"tags"`
	Properties struct {
		CreateTime        string `json:"createTime"`
		ProvisioningState string `json:"provisioningState"`
		Version           string `json:"version"`
		RepoConfiguration *struct {
			Type                string `json:"type"`
			AccountName         string `json:"accountName"`
			ProjectName         string `json:"projectName"`
			RepositoryName      string `json:"repositoryName"`
			CollaborationBranch string `json:"collaborationBranch"`
			RootFolder          string `json:"rootFolder"`
		} `json:"repoConfiguration"`
	} `json:"properties"`
}

// resourceGroup reads the resource group from the factory's resource ID, /subscriptions/<id>/resourceGroups/<group>/providers/...
func (f factory) resourceGroup() string {
	parts := strings.Split(f.ID, "/")
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

type factoryContents struct {
	Pipelines      []pipelineResource
	Datasets       []datasetResource
	LinkedServices []linkedServiceResource
	DataFlows      []dataFlowResource
	Triggers       []triggerResource
}

// reference names another factory resource: a dataset, linked service, data flow or pipeline. Parameters are what the referring entity passes, literal values or expressions.
type reference struct {
	Type          string         `json:"type"`
	ReferenceName string         `json:"referenceName"`
	Parameters    map[string]any `json:"parameters"`
}

type folder struct {
	Name string `json:"name"`
}

// paramSpec declares one parameter: its type (Object, String, Int, Float, Bool, Array or SecureString) and its default.
type paramSpec struct {
	Type         string `json:"type"`
	DefaultValue any    `json:"defaultValue"`
}

type pipelineResource struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Etag       string `json:"etag"`
	Properties struct {
		Description string               `json:"description"`
		Activities  []activity           `json:"activities"`
		Parameters  map[string]paramSpec `json:"parameters"`
		Concurrency int                  `json:"concurrency"`
		Annotations []any                `json:"annotations"`
		Folder      *folder              `json:"folder"`
	} `json:"properties"`
}

// activity is one pipeline activity. Container activities hold more activities in their typeProperties.
type activity struct {
	Name           string          `json:"name"`
	Type           string          `json:"type"`
	State          string          `json:"state"`
	Inputs         []reference     `json:"inputs"`
	Outputs        []reference     `json:"outputs"`
	TypeProperties json.RawMessage `json:"typeProperties"`
}

// activityProperties are the typeProperties fields lineage reads across activity types.
type activityProperties struct {
	// Dataset is what a Lookup activity reads.
	Dataset *reference `json:"dataset"`
	// DataFlow is what an ExecuteDataFlow activity runs.
	DataFlow *reference `json:"dataFlow"`
	// Pipeline is what an ExecutePipeline activity runs.
	Pipeline *reference `json:"pipeline"`
	// The activities ForEach, Until, IfCondition and Switch hold.
	Activities        []activity `json:"activities"`
	IfTrueActivities  []activity `json:"ifTrueActivities"`
	IfFalseActivities []activity `json:"ifFalseActivities"`
	DefaultActivities []activity `json:"defaultActivities"`
	Cases             []struct {
		Activities []activity `json:"activities"`
	} `json:"cases"`
}

func (a activity) properties() activityProperties {
	var p activityProperties
	if len(a.TypeProperties) > 0 {
		_ = json.Unmarshal(a.TypeProperties, &p)
	}
	return p
}

// children are the activities a container activity holds.
func (p activityProperties) children() []activity {
	out := append([]activity{}, p.Activities...)
	out = append(out, p.IfTrueActivities...)
	out = append(out, p.IfFalseActivities...)
	out = append(out, p.DefaultActivities...)
	for _, c := range p.Cases {
		out = append(out, c.Activities...)
	}
	return out
}

type datasetResource struct {
	Name       string `json:"name"`
	Properties struct {
		Type              string               `json:"type"`
		Description       string               `json:"description"`
		LinkedServiceName reference            `json:"linkedServiceName"`
		Parameters        map[string]paramSpec `json:"parameters"`
		TypeProperties    map[string]any       `json:"typeProperties"`
		Schema            json.RawMessage      `json:"schema"`
		Structure         json.RawMessage      `json:"structure"`
		Annotations       []any                `json:"annotations"`
		Folder            *folder              `json:"folder"`
	} `json:"properties"`
}

type linkedServiceResource struct {
	Name       string `json:"name"`
	Properties struct {
		Type           string         `json:"type"`
		Version        string         `json:"version"`
		Description    string         `json:"description"`
		ConnectVia     *reference     `json:"connectVia"`
		TypeProperties map[string]any `json:"typeProperties"`
		Annotations    []any          `json:"annotations"`
	} `json:"properties"`
}

// transformation is a data flow source, sink or transformation step.
type transformation struct {
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Dataset       *reference `json:"dataset"`
	LinkedService *reference `json:"linkedService"`
	Flowlet       *reference `json:"flowlet"`
}

type dataFlowResource struct {
	Name       string `json:"name"`
	Properties struct {
		Type           string  `json:"type"`
		Description    string  `json:"description"`
		Annotations    []any   `json:"annotations"`
		Folder         *folder `json:"folder"`
		TypeProperties struct {
			Sources         []transformation `json:"sources"`
			Sinks           []transformation `json:"sinks"`
			Transformations []transformation `json:"transformations"`
			Script          string           `json:"script"`
			ScriptLines     []string         `json:"scriptLines"`
		} `json:"typeProperties"`
	} `json:"properties"`
}

type triggerPipeline struct {
	PipelineReference reference      `json:"pipelineReference"`
	Parameters        map[string]any `json:"parameters"`
}

type triggerResource struct {
	Name       string `json:"name"`
	Etag       string `json:"etag"`
	Properties struct {
		Type         string            `json:"type"`
		Description  string            `json:"description"`
		RuntimeState string            `json:"runtimeState"`
		Annotations  []any             `json:"annotations"`
		Pipelines    []triggerPipeline `json:"pipelines"`
		// Pipeline is the one pipeline a tumbling window trigger runs.
		Pipeline       *triggerPipeline `json:"pipeline"`
		TypeProperties struct {
			Recurrence *struct {
				Frequency string `json:"frequency"`
				Interval  int    `json:"interval"`
				TimeZone  string `json:"timeZone"`
			} `json:"recurrence"`
			// Frequency and Interval are a tumbling window trigger's.
			Frequency string `json:"frequency"`
			Interval  int    `json:"interval"`
		} `json:"typeProperties"`
	} `json:"properties"`
}

// pipelines are the pipelines a trigger runs.
func (t triggerResource) pipelines() []triggerPipeline {
	out := append([]triggerPipeline{}, t.Properties.Pipelines...)
	if t.Properties.Pipeline != nil {
		out = append(out, *t.Properties.Pipeline)
	}
	return out
}

// pipelineRun is one run as queryPipelineRuns and the run endpoint return it.
type pipelineRun struct {
	RunID        string            `json:"runId"`
	PipelineName string            `json:"pipelineName"`
	Status       string            `json:"status"`
	RunStart     string            `json:"runStart,omitempty"`
	RunEnd       string            `json:"runEnd,omitempty"`
	LastUpdated  string            `json:"lastUpdated,omitempty"`
	DurationInMs *int64            `json:"durationInMs,omitempty"`
	Message      string            `json:"message,omitempty"`
	Parameters   map[string]string `json:"parameters,omitempty"`
	InvokedBy    *struct {
		Name          string `json:"name,omitempty"`
		ID            string `json:"id,omitempty"`
		InvokedByType string `json:"invokedByType,omitempty"`
	} `json:"invokedBy,omitempty"`
}

// activityRun is one activity run. The plugin keeps its error and leaves out its input and output, which can carry connection details.
type activityRun struct {
	ActivityName     string         `json:"activityName"`
	ActivityType     string         `json:"activityType"`
	ActivityRunID    string         `json:"activityRunId"`
	Status           string         `json:"status"`
	ActivityRunStart string         `json:"activityRunStart,omitempty"`
	ActivityRunEnd   string         `json:"activityRunEnd,omitempty"`
	DurationInMs     *int64         `json:"durationInMs,omitempty"`
	Error            *activityError `json:"error,omitempty"`
}

// activityError is what a failed activity run recorded. Data Factory sends one with empty fields for a run that did not fail.
type activityError struct {
	ErrorCode   string `json:"errorCode,omitempty"`
	FailureType string `json:"failureType,omitempty"`
	Message     string `json:"message,omitempty"`
}

// stringsOf keeps the string elements of a list, such as annotations.
func stringsOf(values []any) []string {
	var out []string
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
