package stepfunctions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResourceRefs covers resourceRefs, the one mapping from a Task resource to what it names, for every service it links to.
func TestResourceRefs(t *testing.T) {
	cases := []struct {
		name     string
		resource string
		params   map[string]string
		want     []ref
	}{
		{"lambda direct ARN with alias", "arn:aws:lambda:us-east-1:123456789012:function:enrich:live", nil,
			[]ref{{Type: "Function", Provider: "Lambda", Name: "enrich", Access: accessInvoke, Account: account, Region: region}}},
		{"lambda invoke by name", "arn:aws:states:::lambda:invoke", map[string]string{"FunctionName": "enrich"},
			[]ref{{Type: "Function", Provider: "Lambda", Name: "enrich", Access: accessInvoke}}},
		{"lambda invoke by name and version", "arn:aws:states:::lambda:invoke.waitForTaskToken", map[string]string{"FunctionName": "enrich:3"},
			[]ref{{Type: "Function", Provider: "Lambda", Name: "enrich", Access: accessInvoke}}},
		{"lambda invoke by partial ARN", "arn:aws:states:::lambda:invoke", map[string]string{"FunctionName": "123456789012:function:enrich"},
			[]ref{{Type: "Function", Provider: "Lambda", Name: "enrich", Access: accessInvoke, Account: account}}},
		{"lambda invoke by full ARN", "arn:aws:states:::lambda:invoke", map[string]string{"FunctionName": "arn:aws:lambda:eu-west-1:999999999999:function:other:prod"},
			[]ref{{Type: "Function", Provider: "Lambda", Name: "other", Access: accessInvoke, Account: "999999999999", Region: "eu-west-1"}}},
		{"lambda through the AWS SDK", "arn:aws:states:::aws-sdk:lambda:invoke", map[string]string{"FunctionName": "enrich"},
			[]ref{{Type: "Function", Provider: "Lambda", Name: "enrich", Access: accessInvoke}}},
		{"glue job run to completion", "arn:aws:states:::glue:startJobRun.sync", map[string]string{"JobName": "nightly-etl"},
			[]ref{{Type: "Job", Provider: "Glue", Name: "nightly-etl", Access: accessInvoke}}},
		{"nested state machine", "arn:aws:states:::states:startExecution.sync:2", map[string]string{"StateMachineArn": smARN("child")},
			[]ref{{Type: typeStateMachine, Provider: providerStepFunctions, Name: "child", Access: accessInvoke, Account: account, Region: region}}},
		{"nested state machine alias", "arn:aws:states:::aws-sdk:sfn:startExecution", map[string]string{"StateMachineArn": smARN("child") + ":prod"},
			[]ref{{Type: typeStateMachine, Provider: providerStepFunctions, Name: "child", Access: accessInvoke, Account: account, Region: region}}},
		{"activity", "arn:aws:states:us-east-1:123456789012:activity:approve", nil,
			[]ref{{Type: typeActivity, Provider: providerStepFunctions, Name: "approve", Access: accessInvoke, Account: account, Region: region}}},
		{"sqs send", "arn:aws:states:::sqs:sendMessage", map[string]string{"QueueUrl": "https://sqs.us-east-1.amazonaws.com/123456789012/orders"},
			[]ref{{Type: "Queue", Provider: "SQS", Name: "orders", Access: accessWrite, Account: account, Region: region}}},
		{"sqs receive through the AWS SDK", "arn:aws:states:::aws-sdk:sqs:receiveMessage", map[string]string{"QueueUrl": "http://localhost:4566/000000000000/q"},
			[]ref{{Type: "Queue", Provider: "SQS", Name: "q", Access: accessRead, Account: "000000000000"}}},
		{"sns publish", "arn:aws:states:::sns:publish", map[string]string{"TopicArn": "arn:aws:sns:us-east-1:123456789012:alerts"},
			[]ref{{Type: "Topic", Provider: "SNS", Name: "alerts", Access: accessWrite, Account: account, Region: region}}},
		{"dynamodb get", "arn:aws:states:::dynamodb:getItem", map[string]string{"TableName": "customers"},
			[]ref{{Type: "Table", Provider: "DynamoDB", Name: "customers", Access: accessRead}}},
		{"dynamodb put by ARN", "arn:aws:states:::dynamodb:putItem", map[string]string{"TableName": "arn:aws:dynamodb:us-east-1:123456789012:table/orders"},
			[]ref{{Type: "Table", Provider: "DynamoDB", Name: "orders", Access: accessWrite, Account: account, Region: region}}},
		{"dynamodb query through the AWS SDK", "arn:aws:states:::aws-sdk:dynamodb:query", map[string]string{"TableName": "customers"},
			[]ref{{Type: "Table", Provider: "DynamoDB", Name: "customers", Access: accessRead}}},
		{"s3 get through the AWS SDK", "arn:aws:states:::aws-sdk:s3:getObject", map[string]string{"Bucket": "landing", "Key": "a.csv"},
			[]ref{{Type: "Bucket", Provider: "S3", Name: "landing", Access: accessRead}}},
		{"s3 put through the AWS SDK", "arn:aws:states:::aws-sdk:s3:putObject", map[string]string{"Bucket": "curated"},
			[]ref{{Type: "Bucket", Provider: "S3", Name: "curated", Access: accessWrite}}},
		{"s3 map item reader", "arn:aws:states:::s3:listObjectsV2", map[string]string{"Bucket": "landing"},
			[]ref{{Type: "Bucket", Provider: "S3", Name: "landing", Access: accessRead}}},
		{"kinesis put by ARN", "arn:aws:states:::aws-sdk:kinesis:putRecord", map[string]string{"StreamARN": "arn:aws:kinesis:us-east-1:123456789012:stream/clicks"},
			[]ref{{Type: "Stream", Provider: "Kinesis", Name: "clicks", Access: accessWrite, Account: account, Region: region}}},
		{"firehose put", "arn:aws:states:::aws-sdk:firehose:putRecord", map[string]string{"DeliveryStreamName": "to-lake"},
			[]ref{{Type: "DeliveryStream", Provider: "Firehose", Name: "to-lake", Access: accessWrite}}},
		{"batch has no plugin", "arn:aws:states:::batch:submitJob.sync", map[string]string{"JobQueue": "q", "JobDefinition": "d"}, nil},
		{"ecs has no plugin", "arn:aws:states:::ecs:runTask.sync", map[string]string{"Cluster": "c"}, nil},
		{"a parameter worked out at run time names nothing", "arn:aws:states:::lambda:invoke", map[string]string{}, nil},
		{"glue actions other than a job run name nothing", "arn:aws:states:::aws-sdk:glue:getJob", map[string]string{"JobName": "x"}, nil},
		{"not an ARN", "lambda", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resourceRefs(tc.resource, tc.params))
		})
	}
}

func TestParams(t *testing.T) {
	got := params(
		map[string]any{"FunctionName": "f", "Payload.$": "$", "Count": 3, "Dynamic": "{% $states.input.x %}"},
		map[string]any{"TableName": "t"},
	)
	assert.Equal(t, map[string]string{"FunctionName": "f", "TableName": "t"}, got)
	// A JSONata state whose whole Arguments is an expression names nothing.
	assert.Equal(t, map[string]string{}, params(nil, "{% $states.input %}"))
}

func TestParseDefinition(t *testing.T) {
	def := `{
	  "Comment": "Order pipeline",
	  "StartAt": "Enrich",
	  "States": {
	    "Enrich": {"Type": "Task", "Resource": "arn:aws:states:::lambda:invoke", "Parameters": {"FunctionName": "enrich", "Payload.$": "$"}, "Next": "Fan"},
	    "Fan": {"Type": "Parallel", "Next": "Each", "Branches": [
	      {"StartAt": "Save", "States": {"Save": {"Type": "Task", "Resource": "arn:aws:states:::dynamodb:putItem", "Parameters": {"TableName": "orders"}, "End": true}}},
	      {"StartAt": "Wait", "States": {"Wait": {"Type": "Wait", "Seconds": 5, "End": true}}}
	    ]},
	    "Each": {"Type": "Map", "Next": "Done",
	      "ItemReader": {"Resource": "arn:aws:states:::s3:getObject", "Parameters": {"Bucket": "landing", "Key": "items.json"}},
	      "ItemProcessor": {"StartAt": "Notify", "States": {"Notify": {"Type": "Task", "Resource": "arn:aws:states:::sns:publish", "Arguments": {"TopicArn": "arn:aws:sns:us-east-1:123456789012:alerts"}, "End": true}}}},
	    "Done": {"Type": "Succeed"}
	  }
	}`
	s, err := parseDefinition(def)
	require.NoError(t, err)
	assert.Equal(t, "Order pipeline", s.Comment)
	assert.Equal(t, "Enrich", s.StartAt)
	assert.Equal(t, "JSONPath", s.QueryLanguage)
	assert.Equal(t, 7, s.StateCount)
	assert.Equal(t, 3, s.TaskCount)
	assert.Equal(t, map[string]int{"Task": 3, "Parallel": 1, "Map": 1, "Wait": 1, "Succeed": 1}, s.StateTypes)
	assert.Equal(t, []string{"arn:aws:states:::dynamodb:putItem", "arn:aws:states:::lambda:invoke", "arn:aws:states:::sns:publish"}, s.Resources)
	names := map[string]access{}
	for _, r := range s.Refs {
		names[r.Type+"/"+r.Name] = r.Access
	}
	assert.Equal(t, map[string]access{"Function/enrich": accessInvoke, "Table/orders": accessWrite, "Bucket/landing": accessRead, "Topic/alerts": accessWrite}, names)

	_, err = parseDefinition("not json")
	assert.Error(t, err)
}

func TestLegacyMapIterator(t *testing.T) {
	s, err := parseDefinition(`{"StartAt":"M","QueryLanguage":"JSONata","States":{"M":{"Type":"Map","Iterator":{"StartAt":"T","States":{"T":{"Type":"Task","Resource":"arn:aws:states:::glue:startJobRun","Arguments":{"JobName":"j"},"End":true}}},"End":true}}}`)
	require.NoError(t, err)
	assert.Equal(t, "JSONata", s.QueryLanguage)
	assert.Equal(t, 2, s.StateCount)
	require.Len(t, s.Refs, 1)
	assert.Equal(t, "j", s.Refs[0].Name)
}
