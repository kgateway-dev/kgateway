package backend

import (
	"context"
	"testing"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/utils/ptr"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/istio"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
)

// TestIstioAutoMtlsKeepsBackendTLS covers backends that originate TLS to an external host
// (GCP, AWS Lambda, dynamic forward proxy). They set Cluster.TransportSocket themselves.
// The Istio plugin's transport socket matches include a plaintext catch-all that wins over
// Cluster.TransportSocket in Envoy, so those backends must not get them (see issue #13990).
func TestIstioAutoMtlsKeepsBackendTLS(t *testing.T) {
	gcp := &kgateway.Backend{Spec: kgateway.BackendSpec{Gcp: &kgateway.GcpBackend{Host: "function.run.app"}}}
	withAnnotation := func(value string) *kgateway.Backend {
		b := gcp.DeepCopy()
		b.Annotations = map[string]string{apiannotations.DisableIstioAutoMTLS: value}
		return b
	}
	dfp := func(tls bool) *kgateway.Backend {
		return &kgateway.Backend{Spec: kgateway.BackendSpec{
			DynamicForwardProxy: &kgateway.DynamicForwardProxyBackend{EnableTls: new(tls)},
		}}
	}

	tests := []struct {
		name          string
		backend       *kgateway.Backend
		wantIstioMtls bool
	}{
		{name: "gcp", backend: gcp},
		{name: "gcp with the disable annotation set to true", backend: withAnnotation("true")},
		// An explicit "false" is honoured, even though it re-enables the plaintext catch-all
		// for a backend that originates TLS.
		{name: "gcp with the disable annotation set to false", backend: withAnnotation("false"), wantIstioMtls: true},
		{name: "aws lambda over https", backend: newLambdaBackend("us-east-1", "https://lambda.us-east-1.amazonaws.com:443")},
		{name: "dynamic forward proxy with tls", backend: dfp(true)},
		{name: "aws lambda over http", backend: newLambdaBackend("us-east-1", "http://localstack:4566"), wantIstioMtls: true},
		{name: "dynamic forward proxy without tls", backend: dfp(false), wantIstioMtls: true},
	}

	istioPlugin := istio.NewPlugin(context.Background(), &collections.CommonCollections{
		Settings: apisettings.Settings{EnableIstioAutoMtls: true},
	})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backendIR := buildTranslateFunc(nil, nil, true)(krt.TestingDummyContext{}, tt.backend)
			require.Empty(t, backendIR.errors)
			in := buildBackendObjectIR(tt.backend, backendIR)
			cluster := &envoyclusterv3.Cluster{Name: "test"}
			processBackendForEnvoy(context.Background(), *in, cluster)

			istioPlugin.ContributesPolicies[istio.VirtualIstioGK].ProcessBackend(
				context.Background(),
				istio.IstioSettings{EnableAutoMtls: true},
				*in,
				cluster,
			)

			if tt.wantIstioMtls {
				assert.NotEmpty(t, cluster.GetTransportSocketMatches(), "Istio auto-mTLS should apply: the backend has no TLS of its own or the annotation re-enables it")
				return
			}
			require.NotNil(t, cluster.GetTransportSocket(), "backend should originate TLS itself")
			assert.Empty(t, cluster.GetTransportSocketMatches(), "Istio matches would override the backend's TLS socket")
		})
	}
}
