package kubernetes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

// TestDiscoverFailsWhenConfiguredNamespaceUnreadable checks a run fails rather than succeeding with only the cluster asset when a configured namespace cannot be read, because an unreachable or forbidden API would otherwise make a later run withdraw every asset.
func TestDiscoverFailsWhenConfiguredNamespaceUnreadable(t *testing.T) {
	for name, getErr := range map[string]error{
		"unreachable": errors.New(`Get "https://10.0.0.1/api/v1/namespaces/payments": dial tcp 10.0.0.1:443: connect: connection refused`),
		"forbidden":   apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "payments", errors.New("no access")),
	} {
		t.Run(name, func(t *testing.T) {
			client := fake.NewClientset(namespaceFixture("payments"))
			client.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, getErr
			})
			d := NewDiscoverer(client, &DiscoveryConfig{ClusterName: "prod", Namespaces: []string{"payments"}, DiscoverNamespaces: true})

			result, err := d.Discover(context.Background())
			require.Error(t, err)
			assert.Nil(t, result)
		})
	}
}

// TestDiscoverSkipsMissingConfiguredNamespace checks a configured namespace that no longer exists is skipped, so its assets are withdrawn as the namespace is really gone.
func TestDiscoverSkipsMissingConfiguredNamespace(t *testing.T) {
	client := fake.NewClientset(namespaceFixture("payments"))
	d := NewDiscoverer(client, &DiscoveryConfig{ClusterName: "prod", Namespaces: []string{"payments", "gone"}, DiscoverNamespaces: true})

	result, err := d.Discover(context.Background())
	require.NoError(t, err)
	var names []string
	for _, a := range result.Assets {
		if a.Type == "Namespace" {
			names = append(names, *a.Name)
		}
	}
	assert.Equal(t, []string{"prod/payments"}, names)
}

// TestDiscoverFailsWhenAPIAnswersNotFoundToEverything checks a run fails when the endpoint answers 404 to every request, as a proxy or a wrong API path does, rather than reading every configured namespace as missing and succeeding with nothing.
func TestDiscoverFailsWhenAPIAnswersNotFoundToEverything(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
	}))
	defer srv.Close()

	client, err := k8s.NewForConfig(&rest.Config{Host: srv.URL})
	require.NoError(t, err)
	d := NewDiscoverer(client, &DiscoveryConfig{ClusterName: "prod", Namespaces: []string{"payments"}, DiscoverNamespaces: true})

	result, err := d.Discover(context.Background())
	require.Error(t, err)
	assert.Nil(t, result)
}
