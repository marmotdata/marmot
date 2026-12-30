package kubernetes

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const clusterUID = "7d3f0f0e-5a37-4c4e-9a53-3f1d8f0c2b11"

func systemNamespace() *corev1.Namespace {
	ns := namespaceFixture("kube-system")
	ns.UID = clusterUID
	return ns
}

// answersOf are what the Service loki in the namespace monitoring answers to, as "scope value", with the cluster's id written as "here".
func answersOf(t *testing.T, change func(*corev1.Service), objects ...runtime.Object) []string {
	t.Helper()
	svc := serviceFixture("monitoring", "loki", nil)
	svc.Spec.Ports = []corev1.ServicePort{{Name: "http", Port: 3100}}
	svc.Spec.ClusterIP, svc.Spec.ClusterIPs = "10.43.0.7", []string{"10.43.0.7"}
	if change != nil {
		change(svc)
	}
	result := discover(t, pluginsdk.RawConfig{}, append(objects, namespaceFixture("monitoring"), svc)...)
	asset := findAsset(result, "Service", "monitoring/loki")
	require.NotNil(t, asset)
	answers := []string{}
	for _, id := range asset.AnswersTo {
		where := "everywhere"
		if id.Scope != "" {
			require.Equal(t, "kubernetes:"+clusterUID, id.Scope)
			where = "here"
		}
		assert.Equal(t, pluginsdk.IdentifierHost, id.Kind)
		answers = append(answers, where+" "+id.Value)
	}
	return answers
}

var insideNames = []string{"here loki.monitoring:3100", "here loki.monitoring.svc:3100", "here loki.monitoring.svc.cluster.local:3100"}

func TestServiceAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*corev1.Service)
		want   []string
	}{
		"a plain Service": {want: append([]string{"here 10.43.0.7:3100"}, insideNames...)},
		"several ports, and UDP which no address with a port means": {
			change: func(s *corev1.Service) {
				s.Spec.ClusterIP, s.Spec.ClusterIPs = corev1.ClusterIPNone, []string{corev1.ClusterIPNone}
				s.Spec.Ports = []corev1.ServicePort{{Port: 3100}, {Port: 9095, Protocol: corev1.ProtocolTCP}, {Port: 514, Protocol: corev1.ProtocolUDP}}
			},
			want: append([]string{"here loki.monitoring:9095", "here loki.monitoring.svc:9095", "here loki.monitoring.svc.cluster.local:9095"}, insideNames...),
		},
		"a load balancer on the home network": {
			change: func(s *corev1.Service) {
				s.Spec.Type = corev1.ServiceTypeLoadBalancer
				s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "192.168.1.240"}}
			},
			want: append([]string{"here 10.43.0.7:3100", "here 192.168.1.240:3100"}, insideNames...),
		},
		"a load balancer on the internet": {
			change: func(s *corev1.Service) {
				s.Spec.Type = corev1.ServiceTypeLoadBalancer
				s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{Hostname: "Abc-1.eu-west-1.elb.amazonaws.com"}, {IP: "8.8.4.4"}}
			},
			want: append([]string{"here 10.43.0.7:3100", "everywhere abc-1.eu-west-1.elb.amazonaws.com:3100", "everywhere 8.8.4.4:3100"}, insideNames...),
		},
		"a load balancer named after an annotation": {
			change: func(s *corev1.Service) {
				s.Spec.Type = corev1.ServiceTypeLoadBalancer
				s.Annotations = map[string]string{"service.beta.kubernetes.io/do-loadbalancer-hostname": "Other.example.com,loki.example.com"}
				s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{Hostname: "loki.example.com", IP: "8.8.4.4"}}
			},
			want: append([]string{"here 10.43.0.7:3100", "everywhere 8.8.4.4:3100"}, insideNames...),
		},
		"what anybody can write on a Service": {
			change: func(s *corev1.Service) {
				s.Spec.ExternalIPs = []string{"192.168.1.9"}
				s.Spec.LoadBalancerIP = "192.168.1.10" //nolint:staticcheck // still accepted by the API
				s.Annotations = map[string]string{"external-dns.alpha.kubernetes.io/hostname": "loki.example.com"}
				s.Spec.Ports[0].NodePort = 31000
				s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "192.168.1.11"}}
			},
			want: append([]string{"here 10.43.0.7:3100"}, insideNames...),
		},
		"a name for something outside": {
			change: func(s *corev1.Service) {
				s.Spec.Type, s.Spec.ExternalName, s.Spec.ClusterIP, s.Spec.ClusterIPs = corev1.ServiceTypeExternalName, "loki.example.com", "", nil
			},
			want: []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ElementsMatch(t, tc.want, answersOf(t, tc.change, systemNamespace()))
		})
	}
}

// Without the cluster's id, only what means the same everywhere is an answer, since another cluster has the same names.
func TestAClusterWithoutAnIDAnswersOnlyToPublicAddresses(t *testing.T) {
	assert.Equal(t, []string{"everywhere 8.8.4.4:3100"}, answersOf(t, func(s *corev1.Service) {
		s.Spec.Type = corev1.ServiceTypeLoadBalancer
		s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "8.8.4.4"}, {IP: "192.168.1.240"}}
	}))
}

func TestReadingTheClustersID(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		fails bool
	}{
		"refused":          {err: apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "kube-system", nil)},
		"no answer at all": {err: errors.New("connection reset"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			client := fake.NewClientset(namespaceFixture("monitoring"), systemNamespace())
			client.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, tc.err })
			_, err := (&Source{client: client}).Discover(context.Background(), pluginsdk.RawConfig{})
			if tc.fails {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// What a query calls the namespaces and workloads of a cluster, each kept apart whatever its name holds.
func TestNamespacesAndWorkloadsAnswerToTheirNames(t *testing.T) {
	named := func(config pluginsdk.RawConfig, objects ...runtime.Object) map[string][]string {
		got := map[string][]string{}
		for _, a := range discover(t, config, append(objects, namespaceFixture("media"), deploymentFixture("media", "jellyfin", nil), statefulSetFixture("media", "db", nil), cronJobFixture("media", "nightly"))...).Assets {
			for _, id := range a.AnswersTo {
				assert.Equal(t, pluginsdk.IdentifierObject, id.Kind)
				assert.Equal(t, "kubernetes:"+clusterUID, id.Scope)
				got[a.Type] = append(got[a.Type], id.Value)
			}
		}
		return got
	}
	got := named(nil, systemNamespace())
	assert.Equal(t, []string{"deployment/media/jellyfin"}, got["Deployment"])
	assert.Equal(t, []string{"statefulset/media/db"}, got["StatefulSet"])
	assert.Equal(t, []string{"cronjob/media/nightly"}, got["CronJob"])
	assert.Contains(t, got["Namespace"], "namespace/media")
	got = named(pluginsdk.RawConfig{"cluster_name": "home/a"}, systemNamespace())
	assert.Equal(t, []string{"deployment/media/jellyfin", "cluster/home%2Fa/deployment/media/jellyfin"}, got["Deployment"])
	assert.Empty(t, named(pluginsdk.RawConfig{"cluster_name": "home"}), "the cluster can't be told from another")
}
