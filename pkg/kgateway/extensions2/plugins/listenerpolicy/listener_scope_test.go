package listenerpolicy

import (
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestPortScopedSettings(t *testing.T) {
	pol := &ListenerPolicyIR{
		defaultPolicy: listenerPolicy{
			proxyProtocol: &anypb.Any{},
			tcpKeepalive:  &envoycorev3.TcpKeepalive{KeepaliveProbes: wrapperspb.UInt32(3)},
			http:          &HttpListenerPolicyIr{serverName: new("server")},
		},
		perPortPolicy: map[uint32]listenerPolicy{
			8443: {perConnectionBufferLimitBytes: new(uint32(4096))},
			9443: {tcp: &tcpListenerPolicyIR{}},
		},
	}

	assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive"}, pol.PortScopedSettings(8080),
		"a port without an entry uses the default")
	assert.Equal(t, []string{"perConnectionBufferLimitBytes"}, pol.PortScopedSettings(8443),
		"the entry for a port replaces the default")
	assert.Empty(t, pol.PortScopedSettings(9443), "the entry for 9443 has no port-scoped setting")

	stripped, ok := pol.WithoutPortScoped().(*ListenerPolicyIR)
	require.True(t, ok)
	assert.Empty(t, stripped.PortScopedSettings(8080))
	assert.Empty(t, stripped.PortScopedSettings(8443))
	assert.NotNil(t, stripped.defaultPolicy.http, "the other settings stay")
	assert.NotNil(t, stripped.perPortPolicy[9443].tcp)
	assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive"}, pol.PortScopedSettings(8080), "the policy is not changed")

	var none *ListenerPolicyIR
	assert.Empty(t, none.PortScopedSettings(8080))
}

func TestFilterChainSettings(t *testing.T) {
	pol := &ListenerPolicyIR{
		defaultPolicy: listenerPolicy{proxyProtocol: &anypb.Any{}, http: &HttpListenerPolicyIr{}},
		perPortPolicy: map[uint32]listenerPolicy{
			8443: {tcp: &tcpListenerPolicyIR{}, transportSocketConnectTimeout: durationpb.New(0)},
			9443: {perConnectionBufferLimitBytes: new(uint32(4096))},
		},
	}
	assert.Equal(t, []string{"httpSettings"}, pol.FilterChainSettings(8080), "port-scoped settings are not named")
	assert.Equal(t, []string{"tcpSettings", "transportSocketConnectTimeout"}, pol.FilterChainSettings(8443),
		"the entry for a port replaces the default")
	assert.Empty(t, pol.FilterChainSettings(9443))

	pol.defaultPolicy.clientCertificateValidation = &ir.ClientCertificateValidationIR{}
	assert.Equal(t, []string{"clientCertificateValidation"}, pol.FilterChainSettings(9443),
		"client certificate validation is only set in the default, and counts on every port")

	var none *ListenerPolicyIR
	assert.Empty(t, none.FilterChainSettings(8080))
}

func TestAppliesToFilterChain(t *testing.T) {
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
				assert.Equal(t, tt.want[protocol], pol.AppliesToFilterChain(protocol, true, port), "protocol %s", protocol)
			}
		})
	}

	t.Run("the entry for a port replaces the default", func(t *testing.T) {
		pol := &ListenerPolicyIR{
			defaultPolicy: listenerPolicy{http: &HttpListenerPolicyIr{}},
			perPortPolicy: map[uint32]listenerPolicy{port: {proxyProtocol: &anypb.Any{}}},
		}
		assert.False(t, pol.AppliesToFilterChain(gwv1.HTTPSProtocolType, true, port))
		assert.True(t, pol.AppliesToFilterChain(gwv1.HTTPSProtocolType, true, 9443))
	})

	t.Run("client certificate validation does not apply to a listener that does not terminate TLS", func(t *testing.T) {
		pol := &ListenerPolicyIR{defaultPolicy: listenerPolicy{clientCertificateValidation: &ir.ClientCertificateValidationIR{}}}
		assert.True(t, pol.AppliesToFilterChain(gwv1.TLSProtocolType, true, port))
		assert.False(t, pol.AppliesToFilterChain(gwv1.TLSProtocolType, false, port), "a passthrough listener")
		assert.False(t, pol.AppliesToFilterChain(gwv1.HTTPSProtocolType, false, port))

		pol.defaultPolicy.tcp = &tcpListenerPolicyIR{}
		assert.True(t, pol.AppliesToFilterChain(gwv1.TLSProtocolType, false, port), "tcpSettings still apply to it")
	})

	var none *ListenerPolicyIR
	assert.False(t, none.AppliesToFilterChain(gwv1.HTTPSProtocolType, true, port))
}
