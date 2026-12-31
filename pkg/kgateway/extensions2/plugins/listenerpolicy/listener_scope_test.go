package listenerpolicy

import (
	"reflect"
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestListenerPolicySettings(t *testing.T) {
	// An unlisted setting would survive filtering on every protocol.
	require.Len(t, listenerPolicySettings, reflect.TypeFor[listenerPolicy]().NumField())
	names := make(map[string]bool)
	for _, setting := range listenerPolicySettings {
		assert.False(t, names[setting.name], "duplicate setting %s", setting.name)
		names[setting.name] = true
	}
}

func TestResolveForFilterChain(t *testing.T) {
	const port = uint32(8443)
	tests := []struct {
		name   string
		policy listenerPolicy
		want   map[gwv1.ProtocolType]bool
	}{
		{
			name:   "httpSettings configure an HTTPS filter chain",
			policy: listenerPolicy{http: &HttpListenerPolicyIr{}},
			want:   map[gwv1.ProtocolType]bool{gwv1.HTTPSProtocolType: true},
		},
		{
			name:   "tcpSettings configure a TLS or TCP filter chain",
			policy: listenerPolicy{tcp: &tcpListenerPolicyIR{}},
			want:   map[gwv1.ProtocolType]bool{gwv1.TLSProtocolType: true, gwv1.TCPProtocolType: true},
		},
		{
			name:   "the transport socket connect timeout configures every filter chain but the shared HTTP one",
			policy: listenerPolicy{transportSocketConnectTimeout: durationpb.New(0)},
			want:   map[gwv1.ProtocolType]bool{gwv1.HTTPSProtocolType: true, gwv1.TLSProtocolType: true, gwv1.TCPProtocolType: true},
		},
		{
			name:   "client certificate validation configures the filter chains that terminate TLS",
			policy: listenerPolicy{clientCertificateValidation: &ir.ClientCertificateValidationIR{}},
			want:   map[gwv1.ProtocolType]bool{gwv1.HTTPSProtocolType: true, gwv1.TLSProtocolType: true},
		},
		{
			name:   "port-scoped settings configure no filter chain",
			policy: listenerPolicy{proxyProtocol: &anypb.Any{}, perConnectionBufferLimitBytes: new(uint32(1))},
			want:   map[gwv1.ProtocolType]bool{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol := &ListenerPolicyIR{defaultPolicy: tt.policy}
			for _, protocol := range []gwv1.ProtocolType{gwv1.HTTPProtocolType, gwv1.HTTPSProtocolType, gwv1.TLSProtocolType, gwv1.TCPProtocolType} {
				assert.Equal(t, tt.want[protocol], pol.ResolveForFilterChain(protocol, port, true).Policy != nil, "protocol %s", protocol)
			}
		})
	}

	t.Run("HTTP only reports a shared chain for a matching port", func(t *testing.T) {
		pol := &ListenerPolicyIR{perPortPolicy: map[uint32]listenerPolicy{
			9443: {http: &HttpListenerPolicyIr{serverName: new("other-port")}},
		}}
		assert.Equal(t, FilterChainResolution{}, pol.ResolveForFilterChain(gwv1.HTTPProtocolType, 8080, false))
		assert.Equal(t, FilterChainResolution{SharedHTTP: true}, pol.ResolveForFilterChain(gwv1.HTTPProtocolType, 9443, false))
	})

	t.Run("reuse requires an already isolated policy", func(t *testing.T) {
		http := listenerPolicy{http: &HttpListenerPolicyIr{}}
		defaults := &ListenerPolicyIR{defaultPolicy: http}
		assert.Same(t, defaults, defaults.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true).Policy)
		single := &ListenerPolicyIR{perPortPolicy: map[uint32]listenerPolicy{port: http}}
		assert.Same(t, single, single.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true).Policy)
		single.defaultPolicy.tcp = &tcpListenerPolicyIR{}
		resolved := single.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true).Policy
		require.NotNil(t, resolved)
		assert.NotSame(t, single, resolved)
		assert.Empty(t, resolved.(*ListenerPolicyIR).defaultPolicy)
	})

	t.Run("TCP attachment reads validation from default even with a port entry", func(t *testing.T) {
		pol := &ListenerPolicyIR{
			defaultPolicy: listenerPolicy{clientCertificateValidation: &ir.ClientCertificateValidationIR{}},
			perPortPolicy: map[uint32]listenerPolicy{port: {proxyProtocol: &anypb.Any{}}},
		}
		pass := &listenerPolicyPluginGwPass{}
		tls := pol.ResolveForFilterChain(gwv1.TLSProtocolType, port, true)
		require.NotNil(t, tls.Policy)
		assert.Empty(t, tls.Policy.(*ListenerPolicyIR).perPortPolicy[port])
		assert.True(t, pass.AppliesToTcpFilterChain(tls.Policy, port))
		assert.Nil(t, pol.ResolveForFilterChain(gwv1.TLSProtocolType, port, false).Policy)
	})

	t.Run("fully applicable settings still isolate the selected port", func(t *testing.T) {
		validation := &ir.ClientCertificateValidationIR{RequireClientCertificate: true}
		pol := &ListenerPolicyIR{
			defaultPolicy: listenerPolicy{http: &HttpListenerPolicyIr{}, clientCertificateValidation: validation},
			perPortPolicy: map[uint32]listenerPolicy{
				port: {http: &HttpListenerPolicyIr{serverName: new("selected")}},
				9443: {tcp: &tcpListenerPolicyIR{}, proxyProtocol: &anypb.Any{}},
			},
		}
		for _, selected := range []uint32{port, 10443} {
			result := pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, selected, true)
			require.Empty(t, result.NotApplied)
			require.NotNil(t, result.Policy)
			resolved := result.Policy.(*ListenerPolicyIR)
			assert.Same(t, validation, resolved.GetClientCertificateValidation())
			assert.Same(t, pol.forPort(selected).http, resolved.forPort(selected).http)
			assert.NotContains(t, resolved.perPortPolicy, uint32(9443))
			if selected != port {
				assert.Empty(t, resolved.perPortPolicy)
			}
		}
		assert.Len(t, pol.perPortPolicy, 2)
	})

	t.Run("per-port replaces default except for validation", func(t *testing.T) {
		validation := &ir.ClientCertificateValidationIR{}
		tcp := &tcpListenerPolicyIR{}
		timeout := durationpb.New(0)
		pol := &ListenerPolicyIR{
			defaultPolicy: listenerPolicy{http: &HttpListenerPolicyIr{}, clientCertificateValidation: validation},
			perPortPolicy: map[uint32]listenerPolicy{
				port: {
					proxyProtocol:                 &anypb.Any{},
					tcpKeepalive:                  &envoycorev3.TcpKeepalive{},
					perConnectionBufferLimitBytes: new(uint32(4096)),
					tcp:                           tcp,
					transportSocketConnectTimeout: timeout,
				},
			},
		}
		pass := pol.ResolveForFilterChain(gwv1.TLSProtocolType, port, false)
		assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes"}, pass.PortScoped)
		assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes", "clientCertificateValidation"}, pass.NotApplied)
		require.NotNil(t, pass.Policy)
		passthrough := pass.Policy.(*ListenerPolicyIR)
		assert.Nil(t, passthrough.GetClientCertificateValidation())
		assert.Equal(t, listenerPolicy{tcp: tcp, transportSocketConnectTimeout: timeout}, passthrough.forPort(port))
		assert.Empty(t, passthrough.forPort(9443))

		https := pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true)
		assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes", "tcpSettings"}, https.NotApplied)
		require.NotNil(t, https.Policy)
		terminating := https.Policy.(*ListenerPolicyIR)
		assert.Same(t, validation, terminating.GetClientCertificateValidation())
		assert.Equal(t, listenerPolicy{transportSocketConnectTimeout: timeout}, terminating.forPort(port))
		assert.NotNil(t, pol.forPort(port).proxyProtocol)
		assert.Same(t, validation, pol.GetClientCertificateValidation())
	})
	t.Run("only HTTP settings survive on HTTPS", func(t *testing.T) {
		http := &HttpListenerPolicyIr{serverName: new("server")}
		pol := &ListenerPolicyIR{defaultPolicy: listenerPolicy{http: http, tcp: &tcpListenerPolicyIR{}}}
		result := pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true)
		assert.Equal(t, []string{"tcpSettings"}, result.NotApplied)
		require.NotNil(t, result.Policy)
		assert.Equal(t, listenerPolicy{http: http}, result.Policy.(*ListenerPolicyIR).forPort(port))
	})
	var none *ListenerPolicyIR
	assert.Nil(t, none.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true).Policy)
}
