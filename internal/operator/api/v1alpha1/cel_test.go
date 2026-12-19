package v1alpha1

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

// validateSpec runs the CRD's OpenAPI schema (patterns, lengths and item limits) and its CEL rules on spec the way the API server does at admission.
func validateSpec(t *testing.T, spec map[string]any) field.ErrorList {
	t.Helper()
	data, err := os.ReadFile("../../../../charts/marmot/crds/runs.marmotdata.io_runs.yaml")
	if errors.Is(err, fs.ErrNotExist) {
		// Distributions built from this repository without the Helm chart have no CRD to check.
		t.Skip("CRD not present in this tree")
	}
	require.NoError(t, err)
	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(data, &crd))

	var props apiextensions.JSONSchemaProps
	require.NoError(t, apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &props, nil))
	structural, err := schema.NewStructural(&props)
	require.NoError(t, err)

	obj := map[string]any{"apiVersion": "runs.marmotdata.io/v1alpha1", "kind": "Run", "metadata": map[string]any{"name": "r"}, "spec": spec}
	schemaValidator, _, err := validation.NewSchemaValidator(&props)
	require.NoError(t, err)
	errs := validation.ValidateCustomResource(field.NewPath("root"), obj, schemaValidator)
	celErrs, _ := cel.NewValidator(structural, true, celconfig.PerCallLimit).Validate(context.Background(), field.NewPath("root"), structural, obj, nil, celconfig.RuntimeCELCostBudget)
	return append(errs, celErrs...)
}

func runs() []any {
	return []any{map[string]any{"postgresql": map[string]any{"host": "db"}}}
}

func TestRunRejectsMarmotEnv(t *testing.T) {
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "env": []any{map[string]any{"name": "PG_PASSWORD", "value": "x"}}}))

	for _, name := range []string{"MARMOT_HOST", "MARMOT_PLUGINS_REGISTRY", "MARMOT_API_KEY"} {
		errs := validateSpec(t, map[string]any{"runs": runs(), "env": []any{map[string]any{"name": name, "value": "x"}}})
		assert.NotEmpty(t, errs, name)
	}
}

func TestRunRejectsScheduleWhenServing(t *testing.T) {
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "serve": true}))
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "schedule": "0 * * * *"}))
	assert.NotEmpty(t, validateSpec(t, map[string]any{"runs": runs(), "serve": true, "schedule": "0 * * * *"}))
}

func volume(name, path string) map[string]any {
	return map[string]any{"name": name, "secretName": "s", "mountPath": path}
}

func TestRunVolumes(t *testing.T) {
	ok := []any{
		volume("ch", "/etc/clickhouse"),
		map[string]any{"name": "ca", "secretName": "s", "mountPath": "/certs/ca", "items": []any{map[string]any{"key": "ca.crt", "path": "sub/ca.crt"}}},
	}
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": ok}))

	bad := map[string][]any{
		"config path":     {volume("a", "/config")},
		"under config":    {volume("a", "/config/x")},
		"token path":      {volume("a", "/var/run/secrets/marmot")},
		"under sa dir":    {volume("a", "/var/run/secrets/kubernetes.io/serviceaccount")},
		"parent of token": {volume("a", "/var/run/secrets")},
		"parent var":      {volume("a", "/var")},
		"root":            {volume("a", "/")},
		"inside token":    {volume("a", "/var/run/secrets/marmot/ca")},
		"relative":        {volume("a", "certs")},
		"dotdot":          {volume("a", "/certs/../config")},
		"duplicate name":  {volume("a", "/x"), volume("a", "/y")},
		"duplicate path":  {volume("a", "/x"), volume("b", "/x")},
		"bad name":        {volume("A_b", "/x")},
		"absolute item":   {map[string]any{"name": "a", "secretName": "s", "mountPath": "/x", "items": []any{map[string]any{"key": "k", "path": "/etc/passwd"}}}},
		"dotdot item":     {map[string]any{"name": "a", "secretName": "s", "mountPath": "/x", "items": []any{map[string]any{"key": "k", "path": "a/../../b"}}}},
	}
	for name, vols := range bad {
		assert.NotEmpty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": vols}), name)
	}
}

func TestRunVolumesLimit(t *testing.T) {
	vols := make([]any, 17)
	for i := range vols {
		vols[i] = volume(fmt.Sprintf("v%d", i), fmt.Sprintf("/certs/v%d", i))
	}
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": vols[:16]}))
	assert.NotEmpty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": vols}))
}

func TestRunAllow(t *testing.T) {
	ok := map[string]any{
		"hosts":       []any{"db.internal:5432", "[fd00::1]:5432"},
		"unixSockets": []any{"/var/run/postgresql/.s.PGSQL.5432"},
		"paths":       []any{"/data/shop.duckdb", "/certs"},
	}
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "allow": ok}))

	bad := map[string]map[string]any{
		"host without port":    {"hosts": []any{"db.internal"}},
		"host with path":       {"hosts": []any{"db/x:5432"}},
		"relative path":        {"paths": []any{"data"}},
		"dotdot path":          {"paths": []any{"/data/../config"}},
		"config":               {"paths": []any{"/config"}},
		"under config":         {"paths": []any{"/config/pipeline.yaml"}},
		"token":                {"paths": []any{"/var/run/secrets/marmot/token"}},
		"parent of secrets":    {"paths": []any{"/var/run"}},
		"run secrets":          {"paths": []any{"/run/secrets/x"}},
		"root":                 {"paths": []any{"/"}},
		"socket under secrets": {"unixSockets": []any{"/var/run/secrets/x.sock"}},
		"relative socket":      {"unixSockets": []any{"x.sock"}},
	}
	for name, allow := range bad {
		assert.NotEmpty(t, validateSpec(t, map[string]any{"runs": runs(), "allow": allow}), name)
	}
}

func claim(name, path string) map[string]any {
	return map[string]any{"name": name, "persistentVolumeClaim": map[string]any{"claimName": "kelp-lakehouse"}, "mountPath": path}
}

func TestRunClaimVolumes(t *testing.T) {
	ok := []any{
		claim("lakehouse", "/data"),
		claim("mnt", "/mnt"),
		claim("nested", "/data/lakehouse/2026"),
		map[string]any{"name": "scratch", "persistentVolumeClaim": map[string]any{"claimName": "scratch", "readOnly": false}, "mountPath": "/mnt/scratch"},
		volume("ch", "/etc/clickhouse"),
		// A Secret may still sit under /var/run/secrets beside the operator's own mounts, as before claims existed.
		volume("tls", "/var/run/secrets/tls"),
	}
	assert.Empty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": ok}))

	bad := map[string][]any{
		"hostPath":             {map[string]any{"name": "a", "hostPath": map[string]any{"path": "/"}, "mountPath": "/data"}},
		"emptyDir":             {map[string]any{"name": "a", "emptyDir": map[string]any{}, "mountPath": "/data"}},
		"no source":            {map[string]any{"name": "a", "mountPath": "/data"}},
		"secret and claim":     {map[string]any{"name": "a", "secretName": "s", "persistentVolumeClaim": map[string]any{"claimName": "c"}, "mountPath": "/data"}},
		"claim without name":   {map[string]any{"name": "a", "persistentVolumeClaim": map[string]any{}, "mountPath": "/data"}},
		"claim with items":     {map[string]any{"name": "a", "persistentVolumeClaim": map[string]any{"claimName": "c"}, "mountPath": "/data", "items": []any{map[string]any{"key": "k", "path": "f"}}}},
		"config":               {claim("a", "/config")},
		"under config":         {claim("a", "/config/x")},
		"token":                {claim("a", "/var/run/secrets/marmot")},
		"var run secrets":      {claim("a", "/var/run/secrets")},
		"under var run secret": {claim("a", "/var/run/secrets/tls")},
		"run secrets":          {claim("a", "/run/secrets")},
		"under run secrets":    {claim("a", "/run/secrets/db")},
		"parent of secrets":    {claim("a", "/run")},
		"proc":                 {claim("a", "/proc")},
		"under sys":            {claim("a", "/sys/fs")},
		"dev":                  {claim("a", "/dev")},
		"root":                 {claim("a", "/")},
		"relative":             {claim("a", "data")},
		"dotdot":               {claim("a", "/data/../config")},
		"duplicate path":       {claim("a", "/data"), volume("b", "/data")},
		"outside the roots":    {claim("a", "/scratch")},
		"binaries":             {claim("a", "/usr/local/bin")},
		"libraries":            {claim("a", "/usr/lib")},
		"lib":                  {claim("a", "/lib/x86_64-linux-gnu")},
		"settings":             {claim("a", "/etc/ssl")},
		"home":                 {claim("a", "/home/marmot")},
		"tmp":                  {claim("a", "/tmp")},
		"root prefix":          {claim("a", "/database")},
		"mnt prefix":           {claim("a", "/mntx")},
	}
	for name, vols := range bad {
		assert.NotEmpty(t, validateSpec(t, map[string]any{"runs": runs(), "volumes": vols}), name)
	}
}
