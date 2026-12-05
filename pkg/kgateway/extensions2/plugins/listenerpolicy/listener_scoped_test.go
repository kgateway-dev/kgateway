package listenerpolicy

import (
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestListenerScoped(t *testing.T) {
	ct := time.Unix(1000, 0)
	keepalive := &envoycorev3.TcpKeepalive{KeepaliveProbes: wrapperspb.UInt32(3)}
	full := &ListenerPolicyIR{
		ct: ct,
		defaultPolicy: listenerPolicy{
			tcpKeepalive:                  keepalive,
			transportSocketConnectTimeout: durationpb.New(time.Second),
			http:                          &HttpListenerPolicyIr{serverName: new("server")},
		},
		perPortPolicy: map[uint32]listenerPolicy{
			8443: {
				perConnectionBufferLimitBytes: new(uint32(4096)),
				http:                          &HttpListenerPolicyIr{serverName: new("server-8443")},
			},
			9443: {
				http: &HttpListenerPolicyIr{serverName: new("server-9443")},
			},
		},
	}

	t.Run("keeps only listener-scoped settings of the default", func(t *testing.T) {
		scoped, ok := full.ListenerScoped(8080)
		require.True(t, ok, "the default sets tcpKeepalive")
		assert.True(t, scoped.Equals(&ListenerPolicyIR{
			ct:            ct,
			defaultPolicy: listenerPolicy{tcpKeepalive: keepalive},
		}), "only tcpKeepalive is listener-scoped; got %+v", scoped)
	})

	t.Run("keeps the entry for the port, which replaces the default", func(t *testing.T) {
		scoped, ok := full.ListenerScoped(8443)
		require.True(t, ok, "the entry for 8443 sets perConnectionBufferLimitBytes")
		assert.True(t, scoped.Equals(&ListenerPolicyIR{
			ct:            ct,
			defaultPolicy: listenerPolicy{tcpKeepalive: keepalive},
			perPortPolicy: map[uint32]listenerPolicy{
				8443: {perConnectionBufferLimitBytes: new(uint32(4096))},
			},
		}), "the entries for other ports are dropped; got %+v", scoped)
	})

	t.Run("reports no listener-scoped settings when the entry for the port has none", func(t *testing.T) {
		_, ok := full.ListenerScoped(9443)
		assert.False(t, ok, "the entry for 9443 replaces the default's tcpKeepalive and sets only httpSettings")
	})

	t.Run("does not change the policy", func(t *testing.T) {
		_, _ = full.ListenerScoped(8443)
		assert.NotNil(t, full.defaultPolicy.http, "the full policy keeps its httpSettings")
		assert.Len(t, full.perPortPolicy, 2)
	})
}
