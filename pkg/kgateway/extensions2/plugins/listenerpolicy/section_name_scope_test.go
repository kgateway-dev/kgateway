package listenerpolicy

import (
	"testing"
	"time"

	grpcstatsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/grpc_stats/v3"
	healthcheckv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/health_check/v3"
	envoyhttp "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestValidateSectionNameScope(t *testing.T) {
	sectionName := gwv1.SectionName("https")

	tests := []struct {
		name        string
		spec        *kgateway.ListenerPolicySpec
		errContains []string
	}{
		{
			name: "gateway-wide policy allows port-wide fields in default and perPort",
			spec: &kgateway.ListenerPolicySpec{
				TargetRefs: []shared.LocalPolicyTargetReferenceWithSectionName{
					{
						LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
							Name:  "gw",
						},
					},
				},
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						ProxyProtocol:                 &kgateway.ProxyProtocolConfig{},
						PerConnectionBufferLimitBytes: new(int32(4096)),
						TCPKeepalive:                  &kgateway.TCPKeepalive{},
					},
				},
				PerPort: []kgateway.ListenerPortConfig{
					{
						Port: 8443,
						Listener: kgateway.ListenerConfig{
							PerConnectionBufferLimitBytes: new(int32(8192)),
						},
					},
				},
			},
		},
		{
			name: "sectionName policy allows filter-chain-scoped fields",
			spec: &kgateway.ListenerPolicySpec{
				TargetRefs: []shared.LocalPolicyTargetReferenceWithSectionName{
					{
						LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
							Name:  "gw",
						},
						SectionName: &sectionName,
					},
				},
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						HTTPSettings: &kgateway.HTTPSettings{
							ServerName: new("tenant-a"),
						},
					},
				},
			},
		},
		{
			name: "sectionName policy rejects port-wide fields in default",
			spec: &kgateway.ListenerPolicySpec{
				TargetRefs: []shared.LocalPolicyTargetReferenceWithSectionName{
					{
						LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
							Name:  "gw",
						},
						SectionName: &sectionName,
					},
				},
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						ProxyProtocol:                 &kgateway.ProxyProtocolConfig{},
						TCPKeepalive:                  &kgateway.TCPKeepalive{},
						PerConnectionBufferLimitBytes: new(int32(4096)),
					},
				},
			},
			errContains: []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes", "sectionName"},
		},
		{
			name: "sectionName policy rejects mixed filter-chain and port-wide fields",
			spec: &kgateway.ListenerPolicySpec{
				TargetRefs: []shared.LocalPolicyTargetReferenceWithSectionName{
					{
						LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
							Name:  "gw",
						},
						SectionName: &sectionName,
					},
				},
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						HTTPSettings: &kgateway.HTTPSettings{
							ServerName: new("tenant-a"),
						},
						ProxyProtocol: &kgateway.ProxyProtocolConfig{},
					},
				},
			},
			errContains: []string{"proxyProtocol", "sectionName"},
		},
		{
			name: "sectionName policy rejects port-wide field in perPort",
			spec: &kgateway.ListenerPolicySpec{
				TargetRefs: []shared.LocalPolicyTargetReferenceWithSectionName{
					{
						LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
							Name:  "gw",
						},
						SectionName: &sectionName,
					},
				},
				PerPort: []kgateway.ListenerPortConfig{
					{
						Port: 8443,
						Listener: kgateway.ListenerConfig{
							PerConnectionBufferLimitBytes: new(int32(4096)),
						},
					},
				},
			},
			errContains: []string{"perConnectionBufferLimitBytes", "sectionName"},
		},
		{
			name: "targetSelector with sectionName rejects port-wide field",
			spec: &kgateway.ListenerPolicySpec{
				TargetSelectors: []shared.LocalPolicyTargetSelectorWithSectionName{
					{
						LocalPolicyTargetSelector: shared.LocalPolicyTargetSelector{
							Group: gwv1.GroupName,
							Kind:  "Gateway",
						},
						SectionName: &sectionName,
					},
				},
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						TCPKeepalive: &kgateway.TCPKeepalive{},
					},
				},
			},
			errContains: []string{"tcpKeepalive", "sectionName"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSectionNameScope(tc.spec)
			if len(tc.errContains) == 0 {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, substr := range tc.errContains {
				assert.Contains(t, err.Error(), substr)
			}
		})
	}
}

func TestPerFilterChainHealthCheckAndGrpcStats(t *testing.T) {
	const port = uint32(8443)

	polIR, errs := newListenerPolicyIR(nil, nil, time.Now(), &kgateway.ListenerPolicySpec{
		Default: &kgateway.ListenerDefaultConfig{
			ListenerConfig: kgateway.ListenerConfig{
				HTTPSettings: &kgateway.HTTPSettings{
					HealthCheck: &kgateway.EnvoyHealthCheck{
						Path: "/healthz",
					},
					GrpcStats: &kgateway.GrpcStats{
						StatsForAllMethods: new(true),
					},
				},
			},
		},
	}, ir.ObjectSource{Namespace: "default", Name: "tenant-a-policy"})
	require.Empty(t, errs)
	require.NotNil(t, polIR)

	pass := &listenerPolicyPluginGwPass{
		healthCheckPolicy: make(map[string]*healthcheckv3.HealthCheck),
		grpcStats:         make(map[string]*grpcstatsv3.FilterConfig),
	}

	hcmA := &envoyhttp.HttpConnectionManager{}
	err := pass.ApplyHCM(&ir.HcmContext{
		ListenerPort:    port,
		FilterChainName: "https-a",
		Policy:          polIR,
	}, hcmA)
	require.NoError(t, err)

	filtersA, err := pass.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, ir.FilterChainCommon{FilterChainName: "https-a"})
	require.NoError(t, err)
	require.Len(t, filtersA, 2, "https-a should receive both health_check and grpc_stats filters")

	filtersB, err := pass.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, ir.FilterChainCommon{FilterChainName: "https-b"})
	require.NoError(t, err)
	assert.Empty(t, filtersB, "https-b on the same port must not inherit https-a's filters")
}
