package kubernetes

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// refuse makes the cluster answer a verb on a resource with forbidden in the given namespaces, or everywhere when none are given. For namespaces themselves the name counts.
func refuse(c *k8stesting.Fake, verb, resource string, namespaces ...string) {
	c.PrependReactor(verb, resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
		where := a.GetNamespace()
		if get, ok := a.(k8stesting.GetAction); ok && resource == "namespaces" {
			where = get.GetName()
		}
		for _, ns := range namespaces {
			if ns == where {
				return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no role"))
			}
		}
		if len(namespaces) == 0 {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no role"))
		}
		return false, nil, nil
	})
}

func twoNamespaces() *fake.Clientset {
	labels := map[string]string{"app": "api"}
	return fake.NewClientset(
		namespaceFixture("payments"), namespaceFixture("shop"),
		deploymentFixture("payments", "api", labels), serviceFixture("payments", "api", labels),
		deploymentFixture("shop", "web", labels), serviceFixture("shop", "web", labels),
	)
}

func sentMRNs(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range r.Assets {
		out = append(out, *a.MRN)
	}
	return out
}

func notReadConfig(namespaces ...string) *DiscoveryConfig {
	return &DiscoveryConfig{ClusterName: "prod", Namespaces: namespaces, DiscoverNamespaces: true, DiscoverServices: true, DiscoverDeployments: true}
}

// A kind the role may not list is named as not read, and the other kinds of its namespace are still sent.
func TestDiscoverNamesAKindItMayNotList(t *testing.T) {
	c := twoNamespaces()
	refuse(&c.Fake, "list", "deployments", "payments")
	d := NewDiscoverer(c, notReadConfig())
	result, err := d.Discover(context.Background())
	require.NoError(t, err)

	assert.Equal(t, []pluginsdk.NotRead{{
		Under: d.assetMRN("Namespace", "payments"), Type: "Deployment",
		Reason: "The plugin may not list deployments.apps in the namespace payments. Allow that in its role.",
	}}, result.NotRead)
	sent := sentMRNs(result)
	assert.NotContains(t, sent, d.assetMRN("Deployment", "payments", "api"))
	assert.Contains(t, sent, d.assetMRN("Service", "payments", "api"))
	assert.Contains(t, sent, d.assetMRN("Deployment", "shop", "web"))

	// The next run starts afresh.
	d.client = twoNamespaces()
	result, err = d.Discover(context.Background())
	require.NoError(t, err)
	assert.Empty(t, result.NotRead)
}

// One missing permission reads as one warning however many namespaces it is missing in.
func TestDiscoverGivesOneReasonPerKind(t *testing.T) {
	c := twoNamespaces()
	refuse(&c.Fake, "list", "deployments")
	result, err := NewDiscoverer(c, notReadConfig()).Discover(context.Background())
	require.NoError(t, err)
	require.Len(t, result.NotRead, 2)
	assert.Equal(t, "The plugin may not list deployments.apps in the namespaces payments and shop. Allow that in its role.", result.NotRead[0].Reason)
	assert.Equal(t, result.NotRead[0].Reason, result.NotRead[1].Reason)
	assert.NotEqual(t, result.NotRead[0].Under, result.NotRead[1].Under)

	assert.Equal(t, "the namespaces a, b, c, d, e and 2 more", inNamespaces([]string{"a", "b", "c", "d", "e", "f", "g"}))
}

// A list that fails for another reason is not read either, and the reason says what happened.
func TestDiscoverNamesAKindThatFailed(t *testing.T) {
	c := twoNamespaces()
	c.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("etcdserver: request timed out")
	})
	result, err := NewDiscoverer(c, notReadConfig("shop")).Discover(context.Background())
	require.NoError(t, err)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, "Listing services in the namespace shop failed: etcdserver: request timed out.", result.NotRead[0].Reason)

	result, err = NewDiscoverer(c, notReadConfig("payments", "shop", "shop")).Discover(context.Background())
	require.NoError(t, err)
	require.Len(t, result.NotRead, 2, "a namespace listed twice is read once")
	assert.Equal(t, "Listing services in the namespaces payments and shop failed, first with: etcdserver: request timed out.", result.NotRead[0].Reason)
}

// A configured namespace the role may not get leaves the others to be read.
func TestDiscoverNamesANamespaceItMayNotGet(t *testing.T) {
	c := twoNamespaces()
	refuse(&c.Fake, "get", "namespaces", "payments")
	d := NewDiscoverer(c, notReadConfig("payments", "shop", "payments"))
	result, err := d.Discover(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.NotRead{{
		Under:  d.assetMRN("Namespace", "payments"),
		Reason: "The plugin may not get the namespace payments. Allow that in its role, or take a namespace that no longer exists out of the pipeline.",
	}}, result.NotRead)
	sent := sentMRNs(result)
	assert.NotContains(t, sent, d.assetMRN("Namespace", "payments"))
	assert.NotContains(t, sent, d.assetMRN("Service", "payments", "api"))
	assert.Contains(t, sent, d.assetMRN("Service", "shop", "web"))
}

// Without namespace assets no link says what is in a namespace, so a kind is named by its type alone, and a namespace is read by its name.
func TestDiscoverNotReadWithoutNamespaceAssets(t *testing.T) {
	c := twoNamespaces()
	refuse(&c.Fake, "get", "namespaces")
	refuse(&c.Fake, "list", "deployments", "payments")
	config := notReadConfig("payments", "shop")
	config.DiscoverNamespaces = false
	d := NewDiscoverer(c, config)
	result, err := d.Discover(context.Background())
	require.NoError(t, err)
	require.Len(t, result.NotRead, 1)
	assert.Empty(t, result.NotRead[0].Under)
	assert.Equal(t, "Deployment", result.NotRead[0].Type)
	assert.Contains(t, sentMRNs(result), d.assetMRN("Service", "payments", "api"))

	// When no list worked nothing was read, which is a failure though the cluster asset could be sent.
	refuse(&c.Fake, "list", "*")
	result, err = d.Discover(context.Background())
	require.Error(t, err)
	assert.True(t, apierrors.IsForbidden(err))
	assert.Nil(t, result)
}

// A run stopped half way fails instead of naming everything after that point as not read.
func TestDiscoverFailsWhenStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := twoNamespaces()
	c.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		cancel()
		return true, nil, ctx.Err()
	})
	_, err := NewDiscoverer(c, notReadConfig()).Discover(ctx)
	assert.ErrorIs(t, err, context.Canceled)
}

// A custom resource type is named like a built-in one, and one that belongs to the whole cluster by its asset type alone.
func TestDiscoverNamesCustomResourcesItMayNotList(t *testing.T) {
	dyn := newDynamicCluster(t, crObject("example.com/v1", "Widget", "payments", "orders", nil), crObject("example.com/v1", "Gadget", "", "shared", nil))
	refuse(&dyn.Fake, "list", "widgets")
	refuse(&dyn.Fake, "list", "gadgets")
	s := &Source{client: withAPIs(fake.NewClientset(namespaceFixture("payments"))), dynamic: dyn}
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"cluster_name": "prod",
		"resources": []any{
			map[string]any{"group": "example.com", "kind": "Widget"},
			map[string]any{"group": "example.com", "resource": "gadgets", "asset_type": "Gadget Thing"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.NotRead{
		{Under: mrnOf(t, result, "Namespace", "prod/payments"), Type: "Widget", Reason: "The plugin may not list widgets.example.com in the namespace payments. Allow that in its role."},
		{Type: "Gadget Thing", Reason: "The plugin may not list gadgets.example.com in the cluster. Allow that in its role."},
	}, result.NotRead)
}
