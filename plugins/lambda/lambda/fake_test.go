package lambda

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const acct = "arn:aws:lambda:us-east-1:123456789012:function:"

// fake is an in-memory Lambda holding functions, their reserved concurrency, event source mappings and asynchronous invocation settings. failOn makes the named call fail.
type fake struct {
	functions []types.FunctionConfiguration
	reserved  map[string]int32
	mappings  []types.EventSourceMappingConfiguration
	invoke    map[string]types.FunctionEventInvokeConfig
	failOn    map[string]error
	puts      []int32
	deletes   int
}

func newFake() *fake {
	return &fake{reserved: map[string]int32{}, invoke: map[string]types.FunctionEventInvokeConfig{}, failOn: map[string]error{}}
}

func apiErr(code string) error { return &smithy.GenericAPIError{Code: code, Message: code} }

func (f *fake) addFunction(name string, opts ...func(*types.FunctionConfiguration)) {
	fn := types.FunctionConfiguration{FunctionName: aws.String(name), FunctionArn: aws.String(acct + name), State: types.StateActive, LastUpdateStatus: types.LastUpdateStatusSuccessful}
	for _, o := range opts {
		o(&fn)
	}
	f.functions = append(f.functions, fn)
}

func (f *fake) find(name string) (*types.FunctionConfiguration, error) {
	for i := range f.functions {
		if aws.ToString(f.functions[i].FunctionName) == name {
			return &f.functions[i], nil
		}
	}
	return nil, apiErr("ResourceNotFoundException")
}

func (f *fake) source() *Source {
	return &Source{newClient: func(context.Context, *Config) (lambdaAPI, error) { return f, nil }}
}

func (f *fake) ListFunctions(context.Context, *lambda.ListFunctionsInput, ...func(*lambda.Options)) (*lambda.ListFunctionsOutput, error) {
	return &lambda.ListFunctionsOutput{Functions: f.functions}, f.failOn["ListFunctions"]
}

func (f *fake) ListTags(context.Context, *lambda.ListTagsInput, ...func(*lambda.Options)) (*lambda.ListTagsOutput, error) {
	return &lambda.ListTagsOutput{}, nil
}

func (f *fake) ListEventSourceMappings(_ context.Context, in *lambda.ListEventSourceMappingsInput, _ ...func(*lambda.Options)) (*lambda.ListEventSourceMappingsOutput, error) {
	if err := f.failOn["ListEventSourceMappings"]; err != nil {
		return nil, err
	}
	out := &lambda.ListEventSourceMappingsOutput{}
	for _, m := range f.mappings {
		if in.FunctionName == nil || aws.ToString(m.FunctionArn) == acct+aws.ToString(in.FunctionName) {
			out.EventSourceMappings = append(out.EventSourceMappings, m)
		}
	}
	return out, nil
}

func (f *fake) GetFunctionEventInvokeConfig(_ context.Context, in *lambda.GetFunctionEventInvokeConfigInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionEventInvokeConfigOutput, error) {
	if err := f.failOn["GetFunctionEventInvokeConfig"]; err != nil {
		return nil, err
	}
	c, ok := f.invoke[aws.ToString(in.FunctionName)]
	if !ok {
		return nil, apiErr("ResourceNotFoundException")
	}
	return &lambda.GetFunctionEventInvokeConfigOutput{DestinationConfig: c.DestinationConfig, FunctionArn: c.FunctionArn}, nil
}

func (f *fake) GetFunction(_ context.Context, in *lambda.GetFunctionInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionOutput, error) {
	fn, err := f.find(aws.ToString(in.FunctionName))
	if err != nil {
		return nil, err
	}
	return &lambda.GetFunctionOutput{Configuration: fn}, nil
}

func (f *fake) GetFunctionConcurrency(_ context.Context, in *lambda.GetFunctionConcurrencyInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionConcurrencyOutput, error) {
	if _, err := f.find(aws.ToString(in.FunctionName)); err != nil {
		return nil, err
	}
	out := &lambda.GetFunctionConcurrencyOutput{}
	if r, ok := f.reserved[aws.ToString(in.FunctionName)]; ok {
		out.ReservedConcurrentExecutions = aws.Int32(r)
	}
	return out, nil
}

func (f *fake) GetFunctionConfiguration(_ context.Context, in *lambda.GetFunctionConfigurationInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error) {
	if err := f.failOn["GetFunctionConfiguration"]; err != nil {
		return nil, err
	}
	fn, err := f.find(aws.ToString(in.FunctionName))
	if err != nil {
		return nil, err
	}
	return &lambda.GetFunctionConfigurationOutput{
		FunctionName: fn.FunctionName, FunctionArn: fn.FunctionArn,
		State: fn.State, StateReason: fn.StateReason, StateReasonCode: fn.StateReasonCode,
		LastUpdateStatus: fn.LastUpdateStatus, LastUpdateStatusReason: fn.LastUpdateStatusReason, LastUpdateStatusReasonCode: fn.LastUpdateStatusReasonCode,
	}, nil
}

func (f *fake) PutFunctionConcurrency(_ context.Context, in *lambda.PutFunctionConcurrencyInput, _ ...func(*lambda.Options)) (*lambda.PutFunctionConcurrencyOutput, error) {
	f.reserved[aws.ToString(in.FunctionName)] = aws.ToInt32(in.ReservedConcurrentExecutions)
	f.puts = append(f.puts, aws.ToInt32(in.ReservedConcurrentExecutions))
	return &lambda.PutFunctionConcurrencyOutput{ReservedConcurrentExecutions: in.ReservedConcurrentExecutions}, nil
}

func (f *fake) DeleteFunctionConcurrency(_ context.Context, in *lambda.DeleteFunctionConcurrencyInput, _ ...func(*lambda.Options)) (*lambda.DeleteFunctionConcurrencyOutput, error) {
	delete(f.reserved, aws.ToString(in.FunctionName))
	f.deletes++
	return &lambda.DeleteFunctionConcurrencyOutput{}, nil
}

func toolReq(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:1", Precondition: precondition}
}

func toolConfig(functions ...any) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"credentials": map[string]any{"region": "us-east-1"}, "tools": map[string]any{"functions": functions}}
}
