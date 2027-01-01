package proxy_syncer

import (
	"testing"
	"time"

	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backendconfigpolicy"
	k8splugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/kubernetes"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/registry"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/irtranslator"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// Rotating the Secret a BackendConfigPolicy takes its TLS material from changes the
// CDS cluster without touching the policy. Envoy re-warms that cluster and waits for
// a new EDS response, so the endpoint version has to change along with it.
func TestBackendConfigPolicySecretRotationBumpsEndpointVersion(t *testing.T) {
	ctx := t.Context()

	caV1 := backendTLSConformanceCACert
	caV2 := caV1 + caV1 // a different bundle that is still valid PEM
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "upstream-ca", Namespace: "default", ResourceVersion: "1"},
		Data:       map[string][]byte{"ca.crt": []byte(caV1)},
	}
	policy := &kgateway.BackendConfigPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "bcp-tls", Namespace: "default", Generation: 1},
		Spec: kgateway.BackendConfigPolicySpec{
			TargetRefs: []shared.LocalPolicyTargetReference{{Kind: "Service", Name: "backend-service"}},
			TLS:        &kgateway.TLS{SecretRef: &gwv1.SecretObjectReference{Name: "upstream-ca"}},
		},
	}
	fakeClient := apifake.NewClient(t, newActualBackendTLSTestService(), secret, policy)
	settings := apisettings.Settings{}
	krtopts := krtutil.NewKrtOptions(ctx.Done(), nil)

	commoncol, err := collections.NewCommonCollections(ctx, krtopts, fakeClient, wellknown.DefaultGatewayControllerName, settings)
	require.NoError(t, err)

	plugins := registry.MergePlugins(
		k8splugin.NewPlugin(ctx, commoncol),
		backendconfigpolicy.NewPlugin(ctx, commoncol, nil),
	)
	commoncol.InitPlugins(ctx, plugins, settings)

	translator := &irtranslator.BackendTranslator{
		ContributedBackends: make(map[schema.GroupKind]ir.BackendInit),
		ContributedPolicies: plugins.ContributesPolicies,
		CommonCols:          commoncol,
		Mode:                settings.ValidationMode,
	}
	for gk, backendPlugin := range plugins.ContributesBackends {
		translator.ContributedBackends[gk] = backendPlugin.BackendInit
	}

	ucc := ir.NewUniquelyConnectedClient("test-role", "", nil, ir.PodLocality{})
	uccs := krt.NewStaticCollection(nil, []ir.UniquelyConnectedClient{ucc}, krtopts.ToOptions("UniqueClients")...)
	backends := krt.JoinCollection(
		commoncol.BackendIndex.BackendsWithPolicy(),
		append(krtopts.ToOptions("FinalBackends"), krt.WithJoinUnchecked())...,
	)
	clusters := NewPerClientEnvoyClusters(ctx, krtopts, translator, backends, uccs)
	endpoints := newFinalBackendEndpoints(krtopts, backends, commoncol.Endpoints)

	fakeClient.RunAndWait(ctx.Done())

	clusterCA := func() string {
		fetched := clustersForClient(krt.TestingDummyContext{}, ctx, translator, clusters.base, ucc)
		if len(fetched) != 1 || fetched[0].Cluster.IsNil() {
			return ""
		}
		tlsContext := &envoytlsv3.UpstreamTlsContext{}
		if err := fetched[0].Cluster.Clone().GetTransportSocket().GetTypedConfig().UnmarshalTo(tlsContext); err != nil {
			return ""
		}
		return tlsContext.GetCommonTlsContext().GetValidationContext().GetTrustedCa().GetInlineString()
	}
	endpointVersion := func() uint64 {
		eps := endpoints.List()
		if len(eps) != 1 {
			return 0
		}
		return eps[0].LbEpsEqualityHash
	}

	require.Eventually(t, func() bool {
		return clusterCA() == caV1 && endpointVersion() != 0
	}, 5*time.Second, 50*time.Millisecond)
	before := endpointVersion()

	rotated := secret.DeepCopy()
	rotated.ResourceVersion = "2" // the fake client does not bump it
	rotated.Data["ca.crt"] = []byte(caV2)
	_, err = fakeClient.Kube().CoreV1().Secrets("default").Update(ctx, rotated, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return clusterCA() == caV2 }, 5*time.Second, 50*time.Millisecond,
		"the rotated CA should reach the cluster")
	assert.Eventually(t, func() bool { return endpointVersion() != before }, 5*time.Second, 50*time.Millisecond,
		"the endpoint version should change with the cluster")
}
