package hostidentity

import (
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// files is a fake file system of path to content.
func files(m map[string]string) func(string) (io.ReadCloser, error) {
	return func(path string) (io.ReadCloser, error) {
		content, ok := m[path]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(content)), nil
	}
}

func env(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func TestDetectOffersKubernetesOnlyInACluster(t *testing.T) {
	inCluster := map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}
	mounted := map[string]string{kubernetesTokenFile: "token\n"}

	cases := map[string]struct {
		env   map[string]string
		files map[string]string
		want  []Identity
	}{
		"in a cluster":        {inCluster, mounted, []Identity{{Name: Kubernetes}}},
		"token not mounted":   {inCluster, nil, []Identity{}},
		"not in a cluster":    {nil, mounted, []Identity{}},
		"token mounted empty": {inCluster, map[string]string{kubernetesTokenFile: "\n"}, []Identity{}},
		"nothing configured":  {nil, nil, []Identity{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Detector{Getenv: env(tc.env), Open: files(tc.files)}.Detect()
			assert.Equal(t, tc.want, got)
		})
	}
}

// Marmot's own identity needs only its issuer, so it is offered on Docker,
// a VM or Marmot Cloud as in a cluster, first, with where its keys are.
func TestDetectOffersMarmotsIdentityWhereverThereIsAnIssuer(t *testing.T) {
	d := Detector{Issuer: "https://acme.marmotdata.cloud", JWKSURL: "https://acme.marmotdata.cloud/.well-known/jwks.json", Getenv: env(nil), Open: files(nil)}
	assert.Equal(t, []Identity{{Name: Marmot, Issuer: "https://acme.marmotdata.cloud", JWKSURL: "https://acme.marmotdata.cloud/.well-known/jwks.json"}}, d.Detect())

	d.Getenv = env(map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"})
	d.Open = files(map[string]string{kubernetesTokenFile: "token"})
	inCluster := d.Detect()
	assert.Equal(t, []string{Marmot, Kubernetes}, []string{inCluster[0].Name, inCluster[1].Name})

	assert.Empty(t, Detector{Getenv: env(nil), Open: files(nil)}.Detect(), "without an issuer Marmot cannot mint its identity")
}
