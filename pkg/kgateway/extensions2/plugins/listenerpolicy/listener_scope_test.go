package listenerpolicy

import (
	"testing"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestListenerPolicyScopes(t *testing.T) {
	keepalive := &envoycorev3.TcpKeepalive{KeepaliveProbes: wrapperspb.UInt32(3)}
	pol := &ListenerPolicyIR{
		defaultPolicy: listenerPolicy{
			proxyProtocol: &anypb.Any{},
			tcpKeepalive:  keepalive,
			http:          &HttpListenerPolicyIr{serverName: new("server")},
		},
		perPortPolicy: map[uint32]listenerPolicy{
			8443: {perConnectionBufferLimitBytes: new(uint32(4096))},
			9443: {tcp: &tcpListenerPolicyIR{}},
		},
	}

	assert.Equal(t, []string{"proxyProtocol", "tcpKeepalive"}, pol.PortScopedSettings(8080),
		"a port without an entry uses the default")
	assert.True(t, pol.HasFilterChainScoped(8080), "the default sets httpSettings")

	assert.Equal(t, []string{"perConnectionBufferLimitBytes"}, pol.PortScopedSettings(8443),
		"the entry for a port replaces the default")
	assert.False(t, pol.HasFilterChainScoped(8443), "the entry for 8443 only sets a port-scoped setting")

	assert.Empty(t, pol.PortScopedSettings(9443), "the entry for 9443 has no port-scoped setting")
	assert.True(t, pol.HasFilterChainScoped(9443), "the entry for 9443 sets tcpSettings")

	var none *ListenerPolicyIR
	assert.Empty(t, none.PortScopedSettings(8080))
	assert.False(t, none.HasFilterChainScoped(8080))
}
