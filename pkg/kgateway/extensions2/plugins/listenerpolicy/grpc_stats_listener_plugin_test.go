package listenerpolicy

import (
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	grpcstatsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/grpc_stats/v3"
	healthcheckv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/health_check/v3"
	envoyhcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestConvertGrpcStats(t *testing.T) {
	testCases := []struct {
		name     string
		settings *kgateway.HTTPSettings
		expected *grpcstatsv3.FilterConfig
	}{
		{
			name:     "nil produces no filter config",
			settings: &kgateway.HTTPSettings{},
			expected: nil,
		},
		{
			name: "statsForAllMethods true",
			settings: &kgateway.HTTPSettings{
				GrpcStats: &kgateway.GrpcStats{
					StatsForAllMethods: new(true),
				},
			},
			expected: &grpcstatsv3.FilterConfig{
				PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_StatsForAllMethods{
					StatsForAllMethods: wrapperspb.Bool(true),
				},
			},
		},
		{
			name: "statsForAllMethods false",
			settings: &kgateway.HTTPSettings{
				GrpcStats: &kgateway.GrpcStats{
					StatsForAllMethods: new(false),
				},
			},
			expected: &grpcstatsv3.FilterConfig{
				PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_StatsForAllMethods{
					StatsForAllMethods: wrapperspb.Bool(false),
				},
			},
		},
		{
			name: "enableUpstreamStats with statsForAllMethods",
			settings: &kgateway.HTTPSettings{
				GrpcStats: &kgateway.GrpcStats{
					StatsForAllMethods:  new(true),
					EnableUpstreamStats: new(true),
				},
			},
			expected: &grpcstatsv3.FilterConfig{
				EnableUpstreamStats: true,
				PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_StatsForAllMethods{
					StatsForAllMethods: wrapperspb.Bool(true),
				},
			},
		},
		{
			name: "methodAllowlist grouped by service",
			settings: &kgateway.HTTPSettings{
				GrpcStats: &kgateway.GrpcStats{
					MethodAllowlist: []string{
						"/pkg.Foo/Get",
						"/pkg.Foo/List",
						"/pkg.Bar/Ping",
					},
				},
			},
			expected: &grpcstatsv3.FilterConfig{
				PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_IndividualMethodStatsAllowlist{
					IndividualMethodStatsAllowlist: &envoycorev3.GrpcMethodList{
						Services: []*envoycorev3.GrpcMethodList_Service{
							{Name: "pkg.Foo", MethodNames: []string{"Get", "List"}},
							{Name: "pkg.Bar", MethodNames: []string{"Ping"}},
						},
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := convertGrpcStats(tc.settings)
			if tc.expected == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Truef(t, proto.Equal(tc.expected, got), "expected:\n%v\ngot:\n%v", tc.expected, got)
		})
	}
}

// TestGrpcStatsHttpFilter verifies the plugin renders the grpc_stats HTTP filter
// into the HCM chain before the router, and omits it when unset.
func TestGrpcStatsHttpFilter(t *testing.T) {
	const port = uint32(8080)
	chain := ir.FilterChainCommon{FilterChainName: "listener~8080"}

	t.Run("no grpc_stats filter when unset", func(t *testing.T) {
		p := newTestPass(t)
		applyHCM(t, p, port, chain.FilterChainName, &HttpListenerPolicyIr{})
		got, err := p.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, chain)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("renders grpc_stats filter before router", func(t *testing.T) {
		p := newTestPass(t)
		applyHCM(t, p, port, chain.FilterChainName, &HttpListenerPolicyIr{
			grpcStats: &grpcstatsv3.FilterConfig{
				PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_StatsForAllMethods{
					StatsForAllMethods: wrapperspb.Bool(true),
				},
			},
		})
		got, err := p.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, chain)
		require.NoError(t, err)
		require.Len(t, got, 1)

		assert.Equal(t, "envoy.filters.http.grpc_stats", got[0].Filter.GetName())
		assert.Equal(t, filters.BeforeStage(filters.RouteStage), got[0].Stage)

		var decoded grpcstatsv3.FilterConfig
		require.NoError(t, got[0].Filter.GetTypedConfig().UnmarshalTo(&decoded))
		assert.True(t, decoded.GetStatsForAllMethods().GetValue())
	})
}

// TestHttpFiltersFollowTheirConnectionManager verifies that the health check and gRPC stats
// filters of a policy go to the filter chain whose connection manager the policy configures, and
// not to the other filter chains on the port.
func TestHttpFiltersFollowTheirConnectionManager(t *testing.T) {
	const port = uint32(8443)
	p := newTestPass(t)
	applyHCM(t, p, port, "https-a", &HttpListenerPolicyIr{
		healthCheckPolicy: &healthcheckv3.HealthCheck{PassThroughMode: wrapperspb.Bool(false)},
		grpcStats: &grpcstatsv3.FilterConfig{
			PerMethodStatSpecifier: &grpcstatsv3.FilterConfig_StatsForAllMethods{
				StatsForAllMethods: wrapperspb.Bool(true),
			},
		},
	})
	applyHCM(t, p, port, "https-b", &HttpListenerPolicyIr{})

	got, err := p.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, ir.FilterChainCommon{FilterChainName: "https-a"})
	require.NoError(t, err)
	names := make([]string, 0, len(got))
	for _, f := range got {
		names = append(names, f.Filter.GetName())
	}
	assert.ElementsMatch(t, []string{"envoy.filters.http.health_check", "envoy.filters.http.grpc_stats"}, names,
		"the chain whose policy sets them gets both filters")

	got, err = p.HttpFilters(ir.HttpFiltersContext{ListenerPort: port}, ir.FilterChainCommon{FilterChainName: "https-b"})
	require.NoError(t, err)
	assert.Empty(t, got, "another chain on the same port gets neither filter")
}

func newTestPass(t *testing.T) *listenerPolicyPluginGwPass {
	t.Helper()
	p, ok := NewGatewayTranslationPass(ir.GwTranslationCtx{}, nil).(*listenerPolicyPluginGwPass)
	require.True(t, ok)
	return p
}

func applyHCM(t *testing.T, p *listenerPolicyPluginGwPass, port uint32, chain string, http *HttpListenerPolicyIr) {
	t.Helper()
	pol := &ListenerPolicyIR{defaultPolicy: listenerPolicy{http: http}}
	require.NoError(t, p.ApplyHCM(&ir.HcmContext{ListenerPort: port, FilterChainName: chain, Policy: pol}, &envoyhcm.HttpConnectionManager{}))
}
