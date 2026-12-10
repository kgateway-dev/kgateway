package irtranslator_test

import (
	"context"
	"errors"
	"testing"
	"time"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoycommondnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/common/dns/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoydfpclusterv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dynamic_forward_proxy/v3"
	sockets_raw_buffer "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/raw_buffer/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoy_upstreams_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	envoywellknown "github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/irtranslator"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
	"github.com/kgateway-dev/kgateway/v2/pkg/xds/bootstrap"
)

func newTestBackend(objSrc ir.ObjectSource, port int32) *ir.BackendObjectIR {
	backend := ir.NewBackendObjectIR(objSrc, port, "", "")
	return &backend
}

func translateBackendBase(t *testing.T, bt *irtranslator.BackendTranslator, backend *ir.BackendObjectIR) (*envoyclusterv3.Cluster, error) {
	t.Helper()
	base := bt.TranslateBackendBase(krt.TestingDummyContext{}, t.Context(), backend)
	require.NotNil(t, base)
	return base.Cluster, base.Error
}

func TestBackendTranslatorTranslatesAppProtocol(t *testing.T) {
	var bt irtranslator.BackendTranslator
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)
	backend.AppProtocol = ir.HTTP2AppProtocol
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}

	c, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)
	opts := c.GetTypedExtensionProtocolOptions()["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
	assert.NotNil(t, opts)

	p, err := opts.UnmarshalNew()
	require.NoError(t, err)

	httpOpts, ok := p.(*envoy_upstreams_v3.HttpProtocolOptions)
	assert.True(t, ok)
	assert.NotNil(t, httpOpts.GetExplicitHttpConfig().GetHttp2ProtocolOptions())
}

func TestBackendTranslatorAppliesDnsLookupFamilyToDnsCluster(t *testing.T) {
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)

	var bt irtranslator.BackendTranslator
	bt.CommonCols = &collections.CommonCollections{
		Settings: apisettings.Settings{
			DnsLookupFamily: apisettings.DnsLookupFamilyV4Only,
		},
	}
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				dnsClusterCfg, err := utils.MessageToAny(&envoydnsv3.DnsCluster{})
				require.NoError(t, err)
				out.ClusterDiscoveryType = &envoyclusterv3.Cluster_ClusterType{
					ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
						Name:        "envoy.clusters.dns",
						TypedConfig: dnsClusterCfg,
					},
				}
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}

	cluster, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)

	clusterType := cluster.GetClusterType()
	require.NotNil(t, clusterType)
	var dnsCluster envoydnsv3.DnsCluster
	err = clusterType.GetTypedConfig().UnmarshalTo(&dnsCluster)
	require.NoError(t, err)
	assert.Equal(t, envoycommondnsv3.DnsLookupFamily_V4_ONLY, dnsCluster.GetDnsLookupFamily())
}

// A dynamic forward proxy resolves each host in a sub-cluster, so the
// cluster-wide lookup family must reach the sub-cluster DNS config.
func TestBackendTranslatorAppliesDnsLookupFamilyToDynamicForwardProxyCluster(t *testing.T) {
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)

	var bt irtranslator.BackendTranslator
	bt.CommonCols = &collections.CommonCollections{
		Settings: apisettings.Settings{
			DnsLookupFamily: apisettings.DnsLookupFamilyV4Only,
		},
	}
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				out.ClusterDiscoveryType = &envoyclusterv3.Cluster_ClusterType{
					ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
						Name: utils.DynamicForwardProxyClusterExtensionName,
						TypedConfig: utils.MustMessageToAny(&envoydfpclusterv3.ClusterConfig{
							ClusterImplementationSpecifier: &envoydfpclusterv3.ClusterConfig_SubClustersConfig{
								SubClustersConfig: &envoydfpclusterv3.SubClustersConfig{},
							},
						}),
					},
				}
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}

	cluster, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)

	var dfpCluster envoydfpclusterv3.ClusterConfig
	require.NoError(t, cluster.GetClusterType().GetTypedConfig().UnmarshalTo(&dfpCluster))
	assert.Equal(t, envoycommondnsv3.DnsLookupFamily_V4_ONLY,
		dfpCluster.GetSubClustersConfig().GetDnsClusterConfig().GetDnsLookupFamily())
}

// TestBackendTranslatorHandlesBackendIRErrors validates that when the Backend IR itself
// has pre-existing errors, the translator returns a blackhole cluster and error.
func TestBackendTranslatorHandlesBackendIRErrors(t *testing.T) {
	// Create backend IR errors to simulate validation failures during IR construction.
	// No attached policies needed for this test.
	backendError1 := errors.New("invalid backend hostname")
	backendError2 := errors.New("unsupported backend protocol")
	backend := newTestBackend(ir.ObjectSource{
		Group:     "core",
		Kind:      "Service",
		Name:      "invalid-svc",
		Namespace: "test-ns",
	}, 80)
	backend.Errors = []error{backendError1, backendError2}
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "core", Kind: "Service"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}

	// Validate that the backend IR errors are propagated.
	cluster, err := translateBackendBase(t, &bt, backend)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid backend hostname")
	assert.Contains(t, err.Error(), "unsupported backend protocol")

	// Should return a blackhole cluster when Backend IR has errors
	assert.NotNil(t, cluster)
	assert.Equal(t, "service_test-ns_invalid-svc_80", cluster.GetName())
	assert.Equal(t, envoyclusterv3.Cluster_STATIC, cluster.GetType())
	assert.Empty(t, cluster.GetLoadAssignment().GetEndpoints())

	// Backend IR errors should remain in the backend
	assert.NotEmpty(t, backend.Errors)
	assert.Contains(t, backend.Errors, backendError1)
	assert.Contains(t, backend.Errors, backendError2)
}

// TestBackendTranslatorPropagatesPolicyErrors validates that attached policy IR errors
// are propagated and result in an error return with a blackhole cluster.
func TestBackendTranslatorPropagatesPolicyErrors(t *testing.T) {
	policyError1 := errors.New("invalid TLS certificate")
	policyError2 := errors.New("invalid health check configuration")
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{
			{Group: "gateway.kgateway.dev", Kind: "BackendConfigPolicy"}: {
				{
					GroupKind: schema.GroupKind{Group: "gateway.kgateway.dev", Kind: "BackendConfigPolicy"},
					Errors:    []error{policyError1},
				},
			},
			{Group: "gateway-api", Kind: "BackendTLSPolicy"}: {
				{
					GroupKind: schema.GroupKind{Group: "gateway-api", Kind: "BackendTLSPolicy"},
					Errors:    []error{policyError2},
				},
			},
		},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{
		{Group: "gateway.kgateway.dev", Kind: "BackendConfigPolicy"}: {
			Name: "BackendConfigPolicy",
			ProcessBackend: func(ctx context.Context, polir ir.PolicyIR, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
			},
		},
		{Group: "gateway-api", Kind: "BackendTLSPolicy"}: {
			Name: "BackendTLSPolicy",
			ProcessBackend: func(ctx context.Context, polir ir.PolicyIR, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
			},
		},
	}

	cluster, err := translateBackendBase(t, &bt, backend)
	// Validate that the policy errors are propagated.
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid TLS certificate")
	assert.Contains(t, err.Error(), "invalid health check configuration")

	// Validate that a blackhole cluster is returned when policy errors occur.
	assert.NotNil(t, cluster)
	assert.Equal(t, "kind_namespace_name_0", cluster.GetName())
	assert.Equal(t, envoyclusterv3.Cluster_STATIC, cluster.GetType())
	assert.Empty(t, cluster.GetLoadAssignment().GetEndpoints())

	// Validate that policy errors are not stored in backend.errors
	assert.Empty(t, backend.Errors)
}

// TestBackendTranslatorHandlesXDSValidationErrors validates that when xDS validation fails
// in strict mode, the translator returns a blackhole cluster and error.
func TestBackendTranslatorHandlesXDSValidationErrors(t *testing.T) {
	// Create a mock validator that always returns an error
	mockValidator := &mockValidator{
		validateFunc: func(ctx context.Context, config *envoybootstrapv3.Bootstrap) error {
			return errors.New("envoy validation failed: invalid cluster configuration")
		},
	}

	// BackendIR with no errors.
	backend := newTestBackend(ir.ObjectSource{
		Group:     "core",
		Kind:      "Service",
		Name:      "test-svc",
		Namespace: "test-ns",
	}, 80)
	backend.Errors = nil
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "core", Kind: "Service"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}

	// Set up strict mode and inject the mock validator
	bt.Mode = apisettings.ValidationStrict
	bt.Validator = mockValidator

	cluster, err := translateBackendBase(t, &bt, backend)

	// Should get an error because xDS validation failed
	require.Error(t, err)
	assert.Contains(t, err.Error(), "envoy validation failed")
	assert.Contains(t, err.Error(), "invalid cluster configuration")

	// Should return a blackhole cluster when xDS validation fails
	assert.NotNil(t, cluster)
	assert.Equal(t, "service_test-ns_test-svc_80", cluster.GetName())
	assert.Equal(t, envoyclusterv3.Cluster_STATIC, cluster.GetType())
	assert.Empty(t, cluster.GetLoadAssignment().GetEndpoints())

	// Backend IR should remain clean (xDS errors don't modify backend.errors)
	assert.Empty(t, backend.Errors)
}

func TestBackendTranslatorAppliesGatewayBackendClientCertificate(t *testing.T) {
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)
	backend.GatewayBackendClientCertificate = &ir.GatewayBackendClientCertificateIR{
		Certificate: ir.TLSCertificate{
			CertChain:  []byte("gateway-cert"),
			PrivateKey: []byte("gateway-key"),
		},
	}
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{
			{Group: "gateway-api", Kind: "BackendTLSPolicy"}: {
				{
					GroupKind: schema.GroupKind{Group: "gateway-api", Kind: "BackendTLSPolicy"},
					PolicyIr:  new(testPolicyIR),
				},
			},
		},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{
		{Group: "gateway-api", Kind: "BackendTLSPolicy"}: {
			ProcessBackend: func(ctx context.Context, polir ir.PolicyIR, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
				typedConfig, err := utils.MessageToAny(&envoytlsv3.UpstreamTlsContext{
					Sni: "backend.example.com",
					CommonTlsContext: &envoytlsv3.CommonTlsContext{
						ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{},
					},
				})
				require.NoError(t, err)
				out.TransportSocket = &envoycorev3.TransportSocket{
					Name: envoywellknown.TransportSocketTls,
					ConfigType: &envoycorev3.TransportSocket_TypedConfig{
						TypedConfig: typedConfig,
					},
				}
			},
		},
	}

	cluster, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)
	require.NotNil(t, cluster)
	require.NotNil(t, cluster.TransportSocket)

	tlsContext := &envoytlsv3.UpstreamTlsContext{}
	require.NoError(t, cluster.TransportSocket.GetTypedConfig().UnmarshalTo(tlsContext))
	require.Len(t, tlsContext.GetCommonTlsContext().GetTlsCertificates(), 1)
	assert.Equal(t, "backend.example.com", tlsContext.GetSni())
	assert.Equal(t, "gateway-cert", tlsContext.GetCommonTlsContext().GetTlsCertificates()[0].GetCertificateChain().GetInlineString())
	assert.Equal(t, "gateway-key", tlsContext.GetCommonTlsContext().GetTlsCertificates()[0].GetPrivateKey().GetInlineString())
}

func TestBackendTranslatorDoesNotEnableTLSForGatewayBackendClientCertificate(t *testing.T) {
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)
	backend.GatewayBackendClientCertificate = &ir.GatewayBackendClientCertificateIR{
		Certificate: ir.TLSCertificate{
			CertChain:  []byte("gateway-cert"),
			PrivateKey: []byte("gateway-key"),
		},
	}
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}

	cluster, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)
	require.NotNil(t, cluster)
	assert.Nil(t, cluster.TransportSocket)
}

func TestBackendTranslatorAppliesGatewayBackendClientCertificateToTransportSocketMatches(t *testing.T) {
	backend := newTestBackend(ir.ObjectSource{
		Group:     "group",
		Kind:      "kind",
		Name:      "name",
		Namespace: "namespace",
	}, 0)
	backend.GatewayBackendClientCertificate = &ir.GatewayBackendClientCertificateIR{
		Certificate: ir.TLSCertificate{
			CertChain:  []byte("gateway-cert"),
			PrivateKey: []byte("gateway-key"),
		},
	}
	backend.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{
			{Group: "istio.io", Kind: "Settings"}: {
				{
					GroupKind: schema.GroupKind{Group: "istio.io", Kind: "Settings"},
					PolicyIr:  new(testPolicyIR),
				},
			},
		},
	}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "group", Kind: "kind"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{
		{Group: "istio.io", Kind: "Settings"}: {
			ProcessBackend: func(ctx context.Context, polir ir.PolicyIR, backend ir.BackendObjectIR, out *envoyclusterv3.Cluster) {
				tlsTypedConfig, err := utils.MessageToAny(&envoytlsv3.UpstreamTlsContext{
					Sni: "backend.example.com",
					CommonTlsContext: &envoytlsv3.CommonTlsContext{
						ValidationContextType: &envoytlsv3.CommonTlsContext_ValidationContext{},
						TlsCertificateSdsSecretConfigs: []*envoytlsv3.SdsSecretConfig{
							{Name: "existing-sds-secret"},
						},
					},
				})
				require.NoError(t, err)

				rawBufferTypedConfig, err := utils.MessageToAny(&sockets_raw_buffer.RawBuffer{})
				require.NoError(t, err)

				out.TransportSocketMatches = []*envoyclusterv3.Cluster_TransportSocketMatch{
					{
						Name: "tls-mode-istio",
						TransportSocket: &envoycorev3.TransportSocket{
							Name: envoywellknown.TransportSocketTls,
							ConfigType: &envoycorev3.TransportSocket_TypedConfig{
								TypedConfig: tlsTypedConfig,
							},
						},
					},
					{
						Name: "tls-mode-disabled",
						TransportSocket: &envoycorev3.TransportSocket{
							Name: envoywellknown.TransportSocketRawBuffer,
							ConfigType: &envoycorev3.TransportSocket_TypedConfig{
								TypedConfig: rawBufferTypedConfig,
							},
						},
					},
				}
			},
		},
	}

	cluster, err := translateBackendBase(t, &bt, backend)
	require.NoError(t, err)
	require.NotNil(t, cluster)
	require.Nil(t, cluster.TransportSocket)
	require.Len(t, cluster.TransportSocketMatches, 2)

	tlsContext := &envoytlsv3.UpstreamTlsContext{}
	require.NoError(t, cluster.TransportSocketMatches[0].GetTransportSocket().GetTypedConfig().UnmarshalTo(tlsContext))
	require.Len(t, tlsContext.GetCommonTlsContext().GetTlsCertificates(), 1)
	assert.Equal(t, "backend.example.com", tlsContext.GetSni())
	assert.Equal(t, "gateway-cert", tlsContext.GetCommonTlsContext().GetTlsCertificates()[0].GetCertificateChain().GetInlineString())
	assert.Equal(t, "gateway-key", tlsContext.GetCommonTlsContext().GetTlsCertificates()[0].GetPrivateKey().GetInlineString())
	assert.Nil(t, tlsContext.GetCommonTlsContext().GetTlsCertificateSdsSecretConfigs())
	assert.Equal(t, envoywellknown.TransportSocketRawBuffer, cluster.TransportSocketMatches[1].GetTransportSocket().GetName())
}

// mockValidator is a test implementation of validator.Validator for testing xDS validation errors
type mockValidator struct {
	validateFunc func(ctx context.Context, config *envoybootstrapv3.Bootstrap) error
}

var _ validator.Validator = &mockValidator{}

func (m *mockValidator) Validate(ctx context.Context, config *envoybootstrapv3.Bootstrap) error {
	if m.validateFunc != nil {
		return m.validateFunc(ctx, config)
	}
	return nil
}

type testPolicyIR struct{}

func (t *testPolicyIR) CreationTime() time.Time {
	return time.Time{}
}

func (t *testPolicyIR) Equals(other any) bool {
	_, ok := other.(*testPolicyIR)
	return ok
}

// TestApplyPerClient_StrictModeRejectsInvalidOverlay is a regression test for
// the strict-mode bypass: PerClientClusterOverlay hooks (destrule, waypoint,
// …) mutate the cluster AFTER TranslateBackendBase has validated it. Without
// per-client validation, invalid overlay output would only surface as Envoy
// NACKs at the data plane. The fix runs strict-mode validation on the
// post-overlay cluster too. This test:
//
//  1. Sets up a translator where the validator rejects only clusters that have
//     an OutlierDetection set (the marker of our test overlay).
//  2. Translates the base — passes validation (no outlier).
//  3. Calls ApplyPerClient with an overlay that sets OutlierDetection.
//  4. Asserts the result is an error + the blackhole cluster.
func TestApplyPerClient_StrictModeRejectsInvalidOverlay(t *testing.T) {
	backendIR := ir.NewBackendObjectIR(ir.ObjectSource{
		Group:     "core",
		Kind:      "Service",
		Name:      "svc",
		Namespace: "ns",
	}, 80, "", "")
	backendIR.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}
	backend := &backendIR

	overlayGK := schema.GroupKind{Group: "test", Kind: "DestructiveOverlay"}

	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "core", Kind: "Service"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{
		overlayGK: {
			PerClientClusterOverlay: func(kctx krt.HandlerContext, ctx context.Context, ucc ir.UniquelyConnectedClient, in ir.BackendObjectIR) *sdk.ClusterOverlay {
				return &sdk.ClusterOverlay{
					Mutate: func(out *envoyclusterv3.Cluster) {
						out.OutlierDetection = &envoyclusterv3.OutlierDetection{}
					},
				}
			},
		},
	}
	bt.Mode = apisettings.ValidationStrict
	bt.Validator = &mockValidator{
		validateFunc: func(ctx context.Context, config *envoybootstrapv3.Bootstrap) error {
			for _, c := range config.GetStaticResources().GetClusters() {
				if c.GetOutlierDetection() != nil {
					return errors.New("overlay produced invalid cluster")
				}
			}
			return nil
		},
	}

	ctx := context.Background()
	base := bt.TranslateBackendBase(krt.TestingDummyContext{}, ctx, backend)
	require.NotNil(t, base)
	require.NoError(t, base.Error, "base must pass strict validation (no overlay applied yet)")

	cluster, err := bt.ApplyPerClient(krt.TestingDummyContext{}, ctx, ir.UniquelyConnectedClient{}, backend, base)
	require.Error(t, err, "strict-mode validation must reject invalid overlay output")
	assert.Contains(t, err.Error(), "overlay produced invalid cluster")
	require.NotNil(t, cluster, "must return a blackhole cluster so the snapshot can mark it errored")
	// GetType() reports STATIC for an unset discovery type too, so check the
	// fields that actually distinguish the blackhole from the rejected overlay
	// output: the overlay's mutation must be gone and the blackhole's explicit
	// STATIC type plus empty inline CLA must be present.
	assert.Nil(t, cluster.GetOutlierDetection(), "the blackhole must not carry the rejected overlay mutation")
	require.NotNil(t, cluster.GetClusterDiscoveryType(), "the blackhole sets an explicit discovery type")
	assert.Equal(t, envoyclusterv3.Cluster_STATIC, cluster.GetType())
	require.NotNil(t, cluster.GetLoadAssignment(), "the blackhole carries an empty inline CLA")
	assert.Empty(t, cluster.GetLoadAssignment().GetEndpoints())
}

// TestApplyPerClient_StrictModePassesValidOverlay confirms the validator is
// invoked on the post-overlay cluster — not just invoked a second time — and
// does not reject when the result is valid.
func TestApplyPerClient_StrictModePassesValidOverlay(t *testing.T) {
	backendIR := ir.NewBackendObjectIR(ir.ObjectSource{
		Group:     "core",
		Kind:      "Service",
		Name:      "svc",
		Namespace: "ns",
	}, 80, "", "")
	backendIR.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}
	backend := &backendIR

	overlayGK := schema.GroupKind{Group: "test", Kind: "MarkerOverlay"}

	// Each validation submits one cluster; record them so the test can check
	// what was validated, not merely how often.
	var validated []*envoyclusterv3.Cluster
	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "core", Kind: "Service"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				return nil
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{
		overlayGK: {
			PerClientClusterOverlay: func(kctx krt.HandlerContext, ctx context.Context, ucc ir.UniquelyConnectedClient, in ir.BackendObjectIR) *sdk.ClusterOverlay {
				return &sdk.ClusterOverlay{
					Mutate: func(out *envoyclusterv3.Cluster) {
						out.OutlierDetection = &envoyclusterv3.OutlierDetection{}
					},
				}
			},
		},
	}
	bt.Mode = apisettings.ValidationStrict
	bt.Validator = &mockValidator{
		validateFunc: func(ctx context.Context, config *envoybootstrapv3.Bootstrap) error {
			validated = append(validated, bootstrap.ValidatedClusters(config)...)
			return nil
		},
	}

	ctx := context.Background()
	base := bt.TranslateBackendBase(krt.TestingDummyContext{}, ctx, backend)
	require.NotNil(t, base)
	require.NoError(t, base.Error)
	require.Len(t, validated, 1, "base translation must invoke the validator once")
	assert.Nil(t, validated[0].GetOutlierDetection(), "the base is validated before any overlay runs")

	cluster, err := bt.ApplyPerClient(krt.TestingDummyContext{}, ctx, ir.UniquelyConnectedClient{}, backend, base)
	require.NoError(t, err)
	require.NotNil(t, cluster)
	require.NotNil(t, cluster.OutlierDetection, "overlay mutation must be retained on the returned cluster")
	require.Len(t, validated, 2,
		"strict mode must invoke the validator a second time on the post-overlay cluster")
	assert.NotNil(t, validated[1].GetOutlierDetection(),
		"the second validation must see the overlay's mutation, i.e. the complete per-client cluster")
}

// inlineCLAStrictTranslator builds a strict-mode translator whose only backend
// is a STRICT_DNS cluster with one inline endpoint, and whose validator mimics
// Envoy's logical-DNS check: any cluster without a load_assignment is rejected.
// distribution decides whether the CLA depends on the client.
func inlineCLAStrictTranslator(distribution wellknown.TrafficDistribution, validated *[]*envoyclusterv3.Cluster) *irtranslator.BackendTranslator {
	var bt irtranslator.BackendTranslator
	bt.ContributedBackends = map[schema.GroupKind]ir.BackendInit{
		{Group: "core", Kind: "Service"}: {
			InitEnvoyBackend: func(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
				out.ClusterDiscoveryType = &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_STRICT_DNS}
				eps := ir.NewEndpointsForBackend(in)
				eps.TrafficDistribution = distribution
				eps.Add(ir.PodLocality{}, ir.EndpointWithMd{LbEndpoint: pipeEndpoint("a")})
				return eps
			},
		},
	}
	bt.ContributedPolicies = map[schema.GroupKind]sdk.PolicyPlugin{}
	bt.Mode = apisettings.ValidationStrict
	bt.Validator = &mockValidator{
		validateFunc: func(ctx context.Context, config *envoybootstrapv3.Bootstrap) error {
			for _, c := range bootstrap.ValidatedClusters(config) {
				*validated = append(*validated, c)
				if c.GetLoadAssignment() == nil {
					return errors.New("clusters must have a load_assignment")
				}
			}
			return nil
		},
	}
	return &bt
}

func inlineCLABackend() *ir.BackendObjectIR {
	backendIR := ir.NewBackendObjectIR(ir.ObjectSource{
		Group:     "core",
		Kind:      "Service",
		Name:      "svc",
		Namespace: "ns",
	}, 80, "", "")
	backendIR.AttachedPolicies = ir.AttachedPolicies{
		Policies: map[schema.GroupKind][]ir.PolicyAtt{},
	}
	return &backendIR
}

// TestTranslateBackendBase_ClientIndependentInlineCLAIsBuiltOnBase: a
// ServiceEntry-style STRICT_DNS backend with no traffic distribution and no
// endpoint hook that could apply produces the same CLA for every client, so
// the base carries it, strict mode validates the complete base exactly once,
// and ApplyPerClient has nothing to materialize.
func TestTranslateBackendBase_ClientIndependentInlineCLAIsBuiltOnBase(t *testing.T) {
	var validatedClusters []*envoyclusterv3.Cluster
	bt := inlineCLAStrictTranslator(wellknown.TrafficDistributionAny, &validatedClusters)
	backend := inlineCLABackend()

	ctx := context.Background()
	base := bt.TranslateBackendBase(krt.TestingDummyContext{}, ctx, backend)
	require.NotNil(t, base)
	require.NoError(t, base.Error, "a base that carries its CLA must pass validation")
	require.NotNil(t, base.Cluster.GetLoadAssignment(), "the client-independent CLA must be built onto the base")
	require.Len(t, base.Cluster.GetLoadAssignment().GetEndpoints(), 1)
	require.False(t, base.NeedsInlineCLA(), "a base with its CLA is complete")
	require.Len(t, validatedClusters, 1, "strict mode must validate the complete base exactly once")

	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{Region: "r1", Zone: "z1"})
	perClient, err := bt.ApplyPerClient(krt.TestingDummyContext{}, ctx, ucc, backend, base)
	require.NoError(t, err)
	require.Nil(t, perClient, "no per-client cluster: every client publishes the shared base")
	require.Len(t, validatedClusters, 1, "nothing is re-validated per client")
}

// TestTranslateBackendBase_StrictModeDefersValidationForClientDependentInlineCLA
// is a regression test for strict-mode validation of CLA-built-per-client
// backends. With a traffic distribution that orders endpoints by the client's
// zone, the CLA cannot live on the base; the base then carries no
// LoadAssignment, and validating it would blackhole a valid backend for every
// client (Envoy rejects some CLA-less clusters outright). TranslateBackendBase
// must defer validation to ApplyPerClient, which validates the complete
// per-client cluster.
func TestTranslateBackendBase_StrictModeDefersValidationForClientDependentInlineCLA(t *testing.T) {
	var validatedClusters []*envoyclusterv3.Cluster
	bt := inlineCLAStrictTranslator(wellknown.TrafficDistributionPreferSameZone, &validatedClusters)
	backend := inlineCLABackend()

	ctx := context.Background()
	base := bt.TranslateBackendBase(krt.TestingDummyContext{}, ctx, backend)
	require.NotNil(t, base)
	require.NoError(t, base.Error,
		"the CLA-less base must not be validated (and so must not error): its CLA is built per client")
	require.Nil(t, base.Cluster.GetLoadAssignment(), "a client-dependent CLA must not be built onto the base")
	require.True(t, base.NeedsInlineCLA())
	require.Empty(t, validatedClusters, "validation must be deferred until the per-client CLA exists")

	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{})
	perClient, err := bt.ApplyPerClient(krt.TestingDummyContext{}, ctx, ucc, backend, base)
	require.NoError(t, err, "the complete per-client cluster must pass validation")
	require.NotNil(t, perClient)
	require.NotNil(t, perClient.GetLoadAssignment(), "per-client cluster must carry the built CLA")
	require.Len(t, validatedClusters, 1, "strict mode must validate the complete per-client cluster exactly once")
}
