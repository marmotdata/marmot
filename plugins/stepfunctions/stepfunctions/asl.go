package stepfunctions

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

// The asset types and providers this plugin names, and those it links to. Each target's type and provider match what that service's own Marmot plugin builds, so an edge lands on the asset that plugin catalogues.
const (
	providerStepFunctions = "StepFunctions"
	providerEventBridge   = "EventBridge"

	typeStateMachine = "StateMachine"
	typeActivity     = "Activity"
	typeRule         = "Rule"
	typeSchedule     = "Schedule"
)

// access says how a state uses what it names, which sets the direction and type of the edge.
type access int

const (
	// accessInvoke runs another piece of compute: a function, job or state machine.
	accessInvoke access = iota
	// accessRead reads from a store.
	accessRead
	// accessWrite writes to a store.
	accessWrite
)

// ref is one resource a state machine's definition names.
type ref struct {
	Type     string
	Provider string
	Name     string
	Access   access
	// Account and Region are set when the reference carries them, as an ARN or a queue URL does.
	Account string
	Region  string
}

// definition is the part of an Amazon States Language document this plugin reads.
type definition struct {
	Comment       string           `json:"Comment"`
	StartAt       string           `json:"StartAt"`
	QueryLanguage string           `json:"QueryLanguage"`
	States        map[string]state `json:"States"`
}

type block struct {
	StartAt string           `json:"StartAt"`
	States  map[string]state `json:"States"`
}

// resourceBlock is a Distributed Map's ItemReader or ResultWriter.
type resourceBlock struct {
	Resource   string         `json:"Resource"`
	Parameters map[string]any `json:"Parameters"`
	Arguments  any            `json:"Arguments"`
}

type state struct {
	Type          string         `json:"Type"`
	Resource      string         `json:"Resource"`
	Parameters    map[string]any `json:"Parameters"`
	Arguments     any            `json:"Arguments"`
	Branches      []block        `json:"Branches"`
	Iterator      *block         `json:"Iterator"`
	ItemProcessor *block         `json:"ItemProcessor"`
	ItemReader    *resourceBlock `json:"ItemReader"`
	ResultWriter  *resourceBlock `json:"ResultWriter"`
}

// summary is what the catalog shows of a definition.
type summary struct {
	Comment       string
	StartAt       string
	QueryLanguage string
	StateCount    int
	TaskCount     int
	// StateTypes counts states by type, nested ones included.
	StateTypes map[string]int
	// Resources is every Task resource, sorted and listed once.
	Resources []string
	Refs      []ref
}

// parseDefinition reads a state machine's definition. A definition that does not parse fails the run rather than being catalogued without its states.
func parseDefinition(raw string) (*summary, error) {
	var def definition
	if err := json.Unmarshal([]byte(raw), &def); err != nil {
		return nil, fmt.Errorf("parsing the definition: %w", err)
	}
	s := &summary{Comment: def.Comment, StartAt: def.StartAt, QueryLanguage: def.QueryLanguage, StateTypes: map[string]int{}}
	if s.QueryLanguage == "" {
		s.QueryLanguage = "JSONPath"
	}
	resources := map[string]bool{}
	walkStates(def.States, func(st state) {
		s.StateCount++
		s.StateTypes[st.Type]++
		if st.Type == "Task" && st.Resource != "" {
			s.TaskCount++
			resources[st.Resource] = true
			s.Refs = append(s.Refs, resourceRefs(st.Resource, params(st.Parameters, st.Arguments))...)
		}
		for _, rb := range []*resourceBlock{st.ItemReader, st.ResultWriter} {
			if rb != nil && rb.Resource != "" {
				s.Refs = append(s.Refs, resourceRefs(rb.Resource, params(rb.Parameters, rb.Arguments))...)
			}
		}
	})
	for r := range resources {
		s.Resources = append(s.Resources, r)
	}
	sort.Strings(s.Resources)
	return s, nil
}

// walkStates visits every state, including those inside Parallel branches and Map item processors, in name order so the result never depends on map iteration.
func walkStates(states map[string]state, visit func(state)) {
	names := make([]string, 0, len(states))
	for name := range states {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		st := states[name]
		visit(st)
		for _, b := range st.Branches {
			walkStates(b.States, visit)
		}
		if st.Iterator != nil {
			walkStates(st.Iterator.States, visit)
		}
		if st.ItemProcessor != nil {
			walkStates(st.ItemProcessor.States, visit)
		}
	}
}

// params returns a state's static string parameters: JSONPath states keep them in Parameters, JSONata states in Arguments. A key ending in ".$" or a "{% %}" value is worked out at run time, so it names nothing that can be catalogued and is left out.
func params(parameters map[string]any, arguments any) map[string]string {
	out := map[string]string{}
	add := func(m map[string]any) {
		for k, v := range m {
			s, ok := v.(string)
			if !ok || strings.HasSuffix(k, ".$") || strings.HasPrefix(strings.TrimSpace(s), "{%") {
				continue
			}
			out[k] = s
		}
	}
	add(parameters)
	if m, ok := arguments.(map[string]any); ok {
		add(m)
	}
	return out
}

// resourceRefs is the single place a Task resource and its parameters become the resources they name. It covers direct Lambda and activity ARNs, the optimised integrations (arn:aws:states:::<service>:<action>) and the AWS SDK integrations (arn:aws:states:::aws-sdk:<service>:<action>) for Lambda, Glue, Step Functions, SQS, SNS, DynamoDB, S3, Kinesis and Firehose. Batch, ECS and every other service have no Marmot plugin to link to, so they name nothing.
func resourceRefs(resource string, p map[string]string) []ref {
	if a, err := arn.Parse(resource); err == nil && a.Region != "" {
		switch {
		case a.Service == "lambda" && strings.HasPrefix(a.Resource, "function:"):
			return one(ref{Type: "Function", Provider: "Lambda", Name: lambdaName(strings.TrimPrefix(a.Resource, "function:")), Access: accessInvoke, Account: a.AccountID, Region: a.Region})
		case a.Service == "states" && strings.HasPrefix(a.Resource, "activity:"):
			return one(ref{Type: typeActivity, Provider: providerStepFunctions, Name: strings.TrimPrefix(a.Resource, "activity:"), Access: accessInvoke, Account: a.AccountID, Region: a.Region})
		}
		return nil
	}
	const prefix = ":states:::"
	i := strings.Index(resource, prefix)
	if !strings.HasPrefix(resource, "arn:") || i < 0 {
		return nil
	}
	integration := resource[i+len(prefix):]
	// .sync, .sync:2 and .waitForTaskToken change how the state waits, not what it calls.
	if j := strings.Index(integration, "."); j >= 0 {
		integration = integration[:j]
	}
	parts := strings.Split(integration, ":")
	if len(parts) == 3 && parts[0] == "aws-sdk" {
		return serviceRefs(parts[1], parts[2], p)
	}
	if len(parts) == 2 {
		return serviceRefs(parts[0], parts[1], p)
	}
	return nil
}

// serviceRefs maps one service action and its parameters to what it names. The AWS SDK integrations call Step Functions "sfn" and the optimised ones "states".
func serviceRefs(service, action string, p map[string]string) []ref {
	switch service {
	case "lambda":
		if action != "invoke" && action != "invokeAsync" {
			return nil
		}
		return lambdaRef(p["FunctionName"])
	case "glue":
		if action != "startJobRun" || p["JobName"] == "" {
			return nil
		}
		return one(ref{Type: "Job", Provider: "Glue", Name: p["JobName"], Access: accessInvoke})
	case "states", "sfn":
		if action != "startExecution" && action != "startSyncExecution" {
			return nil
		}
		return stateMachineRef(p["StateMachineArn"])
	case "sqs":
		return queueRef(p["QueueUrl"], storeAccess(action))
	case "sns":
		return arnNamed("Topic", "SNS", firstOf(p, "TopicArn", "TargetArn"), storeAccess(action), func(a arn.ARN) string { return a.Resource })
	case "dynamodb":
		return arnNamed("Table", "DynamoDB", p["TableName"], storeAccess(action), func(a arn.ARN) string { return strings.TrimPrefix(a.Resource, "table/") })
	case "s3":
		if p["Bucket"] == "" {
			return nil
		}
		return one(ref{Type: "Bucket", Provider: "S3", Name: p["Bucket"], Access: storeAccess(action)})
	case "kinesis":
		return arnNamed("Stream", "Kinesis", firstOf(p, "StreamName", "StreamARN"), storeAccess(action), func(a arn.ARN) string { return strings.TrimPrefix(a.Resource, "stream/") })
	case "firehose":
		return arnNamed("DeliveryStream", "Firehose", p["DeliveryStreamName"], storeAccess(action), func(a arn.ARN) string { return strings.TrimPrefix(a.Resource, "deliverystream/") })
	}
	return nil
}

// storeAccess tells a read from a write by the action's verb.
func storeAccess(action string) access {
	for _, verb := range []string{"get", "list", "describe", "query", "scan", "receive", "head", "select", "batchGet"} {
		if strings.HasPrefix(action, verb) {
			return accessRead
		}
	}
	return accessWrite
}

func one(r ref) []ref { return []ref{r} }

func firstOf(p map[string]string, keys ...string) string {
	for _, k := range keys {
		if p[k] != "" {
			return p[k]
		}
	}
	return ""
}

// arnNamed takes a value that is either a plain name or an ARN, and reads the name from the ARN with name.
func arnNamed(assetType, provider, value string, acc access, name func(arn.ARN) string) []ref {
	if value == "" {
		return nil
	}
	r := ref{Type: assetType, Provider: provider, Name: value, Access: acc}
	if a, err := arn.Parse(value); err == nil {
		r.Name, r.Account, r.Region = name(a), a.AccountID, a.Region
	}
	if r.Name == "" {
		return nil
	}
	return one(r)
}

// lambdaRef reads a FunctionName, which may be a name, a name with a version or alias, a partial ARN (account:function:name) or a full ARN. The Lambda plugin names a function without its qualifier.
func lambdaRef(value string) []ref {
	if value == "" {
		return nil
	}
	if a, err := arn.Parse(value); err == nil {
		if !strings.HasPrefix(a.Resource, "function:") {
			return nil
		}
		return one(ref{Type: "Function", Provider: "Lambda", Name: lambdaName(strings.TrimPrefix(a.Resource, "function:")), Access: accessInvoke, Account: a.AccountID, Region: a.Region})
	}
	r := ref{Type: "Function", Provider: "Lambda", Access: accessInvoke}
	if parts := strings.Split(value, ":"); len(parts) >= 3 && parts[1] == "function" {
		r.Account, value = parts[0], strings.Join(parts[2:], ":")
	}
	r.Name = lambdaName(value)
	return one(r)
}

// lambdaName drops a version or alias qualifier.
func lambdaName(nameAndQualifier string) string {
	name, _, _ := strings.Cut(nameAndQualifier, ":")
	return name
}

// stateMachineRef reads a state machine, version or alias ARN.
func stateMachineRef(value string) []ref {
	a, err := arn.Parse(value)
	if err != nil || !strings.HasPrefix(a.Resource, "stateMachine:") {
		return nil
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(a.Resource, "stateMachine:"), ":")
	return one(ref{Type: typeStateMachine, Provider: providerStepFunctions, Name: name, Access: accessInvoke, Account: a.AccountID, Region: a.Region})
}

// queueRef reads a queue URL, https://sqs.<region>.amazonaws.com/<account>/<name>, as the SQS plugin does: the name is the last path segment.
func queueRef(queueURL string, acc access) []ref {
	u, err := url.Parse(queueURL)
	if err != nil || u.Host == "" {
		return nil
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segments) != 2 || segments[1] == "" {
		return nil
	}
	r := ref{Type: "Queue", Provider: "SQS", Name: segments[1], Access: acc, Account: segments[0]}
	if host := strings.Split(u.Host, "."); len(host) >= 3 && host[0] == "sqs" {
		r.Region = host[1]
	}
	return one(r)
}
