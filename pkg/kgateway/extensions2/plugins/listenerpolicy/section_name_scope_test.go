package listenerpolicy

import (
	"testing"
	"time"

	grpcstatsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/grpc_stats/v3"
	healthcheckv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/health_check/v3"
	envoyhttp "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestScopeForSection(t *testing.T) {
	tests := []struct {
		name             string
		spec             *kgateway.ListenerPolicySpec
		wantHasRemaining bool
		errContains      []string
	}{
		{
			name: "filter-chain-scoped fields are allowed unchanged",
			spec: &kgateway.ListenerPolicySpec{
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						HTTPSettings: &kgateway.HTTPSettings{
							ServerName: new("tenant-a"),
						},
					},
				},
			},
			wantHasRemaining: true,
		},
		{
			name: "port-wide-only fields in default are stripped with nothing remaining",
			spec: &kgateway.ListenerPolicySpec{
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						ProxyProtocol:                 &kgateway.ProxyProtocolConfig{},
						TCPKeepalive:                  &kgateway.TCPKeepalive{},
						PerConnectionBufferLimitBytes: new(int32(4096)),
					},
				},
			},
			wantHasRemaining: false,
			errContains:      []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes", "sectionName"},
		},
		{
			name: "mixed filter-chain and port-wide fields strip only port-wide fields",
			spec: &kgateway.ListenerPolicySpec{
				Default: &kgateway.ListenerDefaultConfig{
					ListenerConfig: kgateway.ListenerConfig{
						HTTPSettings: &kgateway.HTTPSettings{
							ServerName: new("tenant-a"),
						},
						ProxyProtocol: &kgateway.ProxyProtocolConfig{},
					},
				},
			},
			wantHasRemaining: true,
			errContains:      []string{"proxyProtocol", "sectionName"},
		},
		{
			name: "port-wide-only field in perPort is stripped with nothing remaining",
			spec: &kgateway.ListenerPolicySpec{
				PerPort: []kgateway.ListenerPortConfig{
					{
						Port: 8443,
						Listener: kgateway.ListenerConfig{
							PerConnectionBufferLimitBytes: new(int32(4096)),
						},
					},
				},
			},
			wantHasRemaining: false,
			errContains:      []string{"perConnectionBufferLimitBytes", "sectionName"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			polIR, errs := newListenerPolicyIR(nil, nil, time.Now(), tc.spec, ir.ObjectSource{Namespace: "default", Name: "test-policy"})
			require.Empty(t, errs, "newListenerPolicyIR must not taint Gateway-wide attachments with sectionName errors")
			scoped, hasRemaining, err := polIR.ScopeForSection()
			assert.Equal(t, tc.wantHasRemaining, hasRemaining)
			if len(tc.errContains) == 0 {
				assert.NoError(t, err)
				assert.Same(t, polIR, scoped)
				return
			}
			require.Error(t, err)
			for _, substr := range tc.errContains {
				assert.Contains(t, err.Error(), substr)
			}
			if !tc.wantHasRemaining {
				assert.Nil(t, scoped)
				return
			}
			require.NotNil(t, scoped)
			assert.NotSame(t, polIR, scoped, "stripping port-wide fields must not mutate the original IR")
			assert.Nil(t, scoped.defaultPolicy.proxyProtocol)
			assert.Nil(t, scoped.defaultPolicy.tcpKeepalive)
			assert.Nil(t, scoped.defaultPolicy.perConnectionBufferLimitBytes)
			assert.NotNil(t, scoped.defaultPolicy.http, "filter-chain-scoped fields must be preserved")
			assert.NotNil(t, polIR.defaultPolicy.proxyProtocol, "original IR must retain port-wide fields for Gateway-wide attachments")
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
