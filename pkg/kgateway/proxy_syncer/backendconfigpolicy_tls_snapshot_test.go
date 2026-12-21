package proxy_syncer

import (
	"testing"
	"time"

	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoywellknown "github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/cert"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	backendconfigplugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backendconfigpolicy"
	k8splugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/kubernetes"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/registry"
	kgtranslator "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestPerClientSnapshotEndpointVersionBumpsWhenBackendConfigPolicyTLSSecretRotates
// reproduces a TLS Secret referenced by BackendConfigPolicy being rotated in
// place: CDS must pick up the new CA, and EDS must be bumped alongside it so
// the Envoy cluster does not stay in warming state waiting for an EDS update.
func TestPerClientSnapshotEndpointVersionBumpsWhenBackendConfigPolicyTLSSecretRotates(t *testing.T) {
	ctx := t.Context()

	initialCA, _, err := cert.GenerateSelfSignedCertKey("backend.example.com", nil, nil)
	require.NoError(t, err)
	rotatedCA, _, err := cert.GenerateSelfSignedCertKey("backend.example.com", nil, nil)
	require.NoError(t, err)
	require.NotEqual(t, initialCA, rotatedCA)

	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:            "upstream-ca",
			Namespace:       "default",
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"ca.crt": initialCA,
		},
	}

	gatewayClass := &gwv1.GatewayClass{
		TypeMeta: metav1.TypeMeta{
			APIVersion: gwv1.GroupVersion.String(),
			Kind:       "GatewayClass",
		},
		ObjectMeta: metav1.ObjectMeta{Name: "example-gateway-class"},
		Spec: gwv1.GatewayClassSpec{
			ControllerName: gwv1.GatewayController(wellknown.DefaultGatewayControllerName),
		},
	}
	gateway := &gwv1.Gateway{
		TypeMeta: metav1.TypeMeta{
			APIVersion: gwv1.GroupVersion.String(),
			Kind:       "Gateway",
		},
		ObjectMeta: metav1.ObjectMeta{Name: "example-gateway", Namespace: "default"},
		Spec: gwv1.GatewaySpec{
			GatewayClassName: "example-gateway-class",
			Listeners: []gwv1.Listener{{
				Name:     "http",
				Protocol: gwv1.HTTPProtocolType,
				Port:     80,
			}},
		},
	}
	httpRoute := &gwv1.HTTPRoute{
		TypeMeta: metav1.TypeMeta{
			APIVersion: gwv1.GroupVersion.String(),
			Kind:       "HTTPRoute",
		},
		ObjectMeta: metav1.ObjectMeta{Name: "example-route", Namespace: "default"},
		Spec: gwv1.HTTPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{Name: "example-gateway"}},
			},
			Hostnames: []gwv1.Hostname{"abc.example.com"},
			Rules: []gwv1.HTTPRouteRule{{
				Matches: []gwv1.HTTPRouteMatch{{
					Path: &gwv1.HTTPPathMatch{
						Type:  new(gwv1.PathMatchExact),
						Value: new("/bcp-tls"),
					},
				}},
				BackendRefs: []gwv1.HTTPBackendRef{{
					BackendRef: gwv1.BackendRef{
						BackendObjectReference: gwv1.BackendObjectReference{
							Group: new(gwv1.Group("")),
							Kind:  new(gwv1.Kind("Service")),
							Name:  "backend-service",
							Port:  new(gwv1.PortNumber(443)),
						},
					},
				}},
			}},
		},
	}
	bcp := &kgateway.BackendConfigPolicy{
		TypeMeta: metav1.TypeMeta{
			APIVersion: kgateway.GroupVersion.String(),
			Kind:       wellknown.BackendConfigPolicyGVK.Kind,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:              "bcp-tls",
			Namespace:         "default",
			Generation:        1,
			CreationTimestamp: metav1.NewTime(time.Now()),
		},
		Spec: kgateway.BackendConfigPolicySpec{
			TargetRefs: []shared.LocalPolicyTargetReference{{
				Group: "",
				Kind:  "Service",
				Name:  "backend-service",
			}},
			TLS: &kgateway.TLS{
				SecretRef: &gwv1.SecretObjectReference{
					Name: "upstream-ca",
				},
				Sni: new("backend.example.com"),
			},
		},
	}

	fakeClient := apifake.NewClient(
		t,
		gatewayClass,
		gateway,
		httpRoute,
		newActualBackendTLSTestService(),
		secret,
		bcp,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
	)
	settings := apisettings.Settings{}
	krtopts := krtutil.NewKrtOptions(ctx.Done(), nil)

	commoncol, err := collections.NewCommonCollections(
		ctx,
		krtopts,
		fakeClient,
		wellknown.DefaultGatewayControllerName,
		settings,
	)
	require.NoError(t, err)

	plugins := registry.MergePlugins(
		k8splugin.NewPlugin(ctx, commoncol),
		backendconfigplugin.NewPlugin(ctx, commoncol, nil),
	)
	commoncol.InitPlugins(ctx, plugins, settings)

	translator := kgtranslator.NewCombinedTranslator(ctx, plugins, commoncol, nil)
	translator.Init(ctx)

	ucc := ir.NewUniquelyConnectedClient(
		xds.OwnerNamespaceNameID(wellknown.GatewayApiProxyValue, "default", "example-gateway"),
		"",
		nil,
		ir.PodLocality{},
	)
	uccs := krt.NewStaticCollection(nil, []ir.UniquelyConnectedClient{ucc}, krtopts.ToOptions("UniqueClients")...)
	finalBackends := krt.JoinCollection(
		commoncol.BackendIndex.BackendsWithPolicy(),
		append(krtopts.ToOptions("FinalBackends"), krt.WithJoinUnchecked())...,
	)

	mostXdsSnapshots := krt.NewCollection(commoncol.GatewayIndex.Gateways, func(kctx krt.HandlerContext, gw ir.Gateway) *GatewayXdsResources {
		xdsSnap, reportsMap := translator.TranslateGateway(kctx, ctx, gw)
		if xdsSnap == nil {
			return nil
		}
		return &toTranslationOutput(gw, *xdsSnap, reportsMap, clusterScoping{}).Xds
	}, krtopts.ToOptions("MostXdsSnapshots")...)

	epPerClient := NewPerClientEnvoyEndpoints(
		krtopts,
		uccs,
		newFinalBackendEndpoints(krtopts, finalBackends, commoncol.Endpoints),
		translator.ResolveEndpoints,
		translator.BuildClusterLoadAssignment,
	)
	clustersPerClient := NewPerClientEnvoyClusters(
		ctx,
		krtopts,
		translator.GetBackendTranslator(),
		finalBackends,
		uccs,
	)
	snapshots := snapshotPerClient(krtopts, uccs, mostXdsSnapshots, epPerClient, clustersPerClient, clusterScoping{})

	fakeClient.RunAndWait(ctx.Done())

	clusterName := "kube_default_backend-service_443"
	require.Eventually(t, func() bool {
		return commoncol.HasSynced() &&
			plugins.HasSynced() &&
			translator.HasSynced() &&
			finalBackends.HasSynced() &&
			mostXdsSnapshots.HasSynced() &&
			snapshots.HasSynced()
	}, 5*time.Second, 50*time.Millisecond)

	upstreamCA := func() string {
		cluster := fetchClusterFromSnapshot(snapshots, ucc.ResourceName(), clusterName)
		if cluster == nil {
			return ""
		}
		transportSocket := cluster.GetTransportSocket()
		if transportSocket == nil || transportSocket.GetName() != envoywellknown.TransportSocketTls {
			return ""
		}
		tlsContext := &envoytlsv3.UpstreamTlsContext{}
		if err := transportSocket.GetTypedConfig().UnmarshalTo(tlsContext); err != nil {
			return ""
		}
		return tlsContext.GetCommonTlsContext().GetValidationContext().GetTrustedCa().GetInlineString()
	}

	require.Eventually(t, func() bool {
		return upstreamCA() == string(initialCA) &&
			fetchEndpointFromSnapshot(snapshots, ucc.ResourceName(), clusterName) != nil
	}, 5*time.Second, 50*time.Millisecond)
	initialEndpointVersion := snapshotEndpointVersion(snapshots, ucc.ResourceName())
	require.NotEmpty(t, initialEndpointVersion)

	rotated := secret.DeepCopy()
	rotated.ResourceVersion = "2"
	rotated.Data["ca.crt"] = rotatedCA
	_, err = fakeClient.Kube().CoreV1().Secrets("default").Update(ctx, rotated, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return upstreamCA() == string(rotatedCA)
	}, 5*time.Second, 50*time.Millisecond, "CDS should pick up the rotated TLS CA")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		require.NotEqual(c, initialEndpointVersion, snapshotEndpointVersion(snapshots, ucc.ResourceName()),
			"rotating a Secret referenced by BackendConfigPolicy must bump the EDS version alongside CDS")
	}, 5*time.Second, 50*time.Millisecond)
}
