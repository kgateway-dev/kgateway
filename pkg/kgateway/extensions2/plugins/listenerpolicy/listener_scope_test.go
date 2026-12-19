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

func TestResolveForFilterChain(t *testing.T) {
	const port = uint32(8443)
	var (
		http       = &HttpListenerPolicyIr{serverName: new("server")}
		tcp        = &tcpListenerPolicyIR{}
		timeout    = durationpb.New(0)
		clientCert = &ir.ClientCertificateValidationIR{}
	)
	tests := []struct {
		name          string
		policy        listenerPolicy
		protocol      gwv1.ProtocolType
		terminatesTLS bool
		// want is what the filter chain applies, nil for nothing.
		want           *listenerPolicy
		wantNotApplied []string
		wantPortWide   []string
	}{
		{
			name:     "an HTTPS filter chain applies httpSettings and the transport socket connect timeout",
			policy:   listenerPolicy{http: http, transportSocketConnectTimeout: timeout},
			protocol: gwv1.HTTPSProtocolType,
			want:     &listenerPolicy{http: http, transportSocketConnectTimeout: timeout},
		},
		{
			name:     "a TLS or TCP filter chain applies tcpSettings",
			policy:   listenerPolicy{tcp: tcp},
			protocol: gwv1.TCPProtocolType,
			want:     &listenerPolicy{tcp: tcp},
		},
		{
			name: "port-wide settings are not applied, and the rest is",
			policy: listenerPolicy{
				proxyProtocol: &anypb.Any{}, tcpKeepalive: &envoycorev3.TcpKeepalive{KeepaliveProbes: wrapperspb.UInt32(3)},
				perConnectionBufferLimitBytes: new(uint32(1)), http: http,
			},
			protocol:       gwv1.HTTPSProtocolType,
			want:           &listenerPolicy{http: http},
			wantNotApplied: []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes"},
			wantPortWide:   []string{"proxyProtocol", "tcpKeepalive", "perConnectionBufferLimitBytes"},
		},
		{
			name:           "settings for the filter chains of other protocols are not applied, and the rest is",
			policy:         listenerPolicy{http: http, tcp: tcp},
			protocol:       gwv1.HTTPSProtocolType,
			want:           &listenerPolicy{http: http},
			wantNotApplied: []string{"tcpSettings"},
		},
		{
			name:           "nothing is applied when only port-wide settings are set",
			policy:         listenerPolicy{proxyProtocol: &anypb.Any{}},
			protocol:       gwv1.TLSProtocolType,
			terminatesTLS:  true,
			wantNotApplied: []string{"proxyProtocol"},
			wantPortWide:   []string{"proxyProtocol"},
		},
		{
			name:          "client certificate validation applies where the listener terminates TLS",
			policy:        listenerPolicy{clientCertificateValidation: clientCert},
			protocol:      gwv1.TLSProtocolType,
			terminatesTLS: true,
			want:          &listenerPolicy{clientCertificateValidation: clientCert},
		},
		{
			name:           "client certificate validation does not apply to a passthrough listener",
			policy:         listenerPolicy{proxyProtocol: &anypb.Any{}, clientCertificateValidation: clientCert},
			protocol:       gwv1.TLSProtocolType,
			wantNotApplied: []string{"proxyProtocol", "clientCertificateValidation"},
			wantPortWide:   []string{"proxyProtocol"},
		},
		{
			name:           "client certificate validation does not apply to a TCP listener",
			policy:         listenerPolicy{clientCertificateValidation: clientCert, tcp: tcp},
			protocol:       gwv1.TCPProtocolType,
			want:           &listenerPolicy{tcp: tcp},
			wantNotApplied: []string{"clientCertificateValidation"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol := &ListenerPolicyIR{defaultPolicy: tt.policy}
			got := pol.ResolveForFilterChain(tt.protocol, port, tt.terminatesTLS)
			assert.Equal(t, tt.wantNotApplied, got.NotApplied)
			assert.Equal(t, tt.wantPortWide, got.PortWide)
			assert.False(t, got.SharedFilterChain)
			if tt.want == nil {
				assert.Nil(t, got.Policy)
				return
			}
			resolved, ok := got.Policy.(*ListenerPolicyIR)
			require.True(t, ok)
			assert.Equal(t, *tt.want, resolved.defaultPolicy)
			if len(tt.wantNotApplied) == 0 {
				assert.Same(t, pol, resolved, "a policy applied in full is returned as is")
			}
		})
	}

	t.Run("an HTTP listener applies nothing: its filter chain is shared", func(t *testing.T) {
		pol := &ListenerPolicyIR{defaultPolicy: listenerPolicy{http: http, proxyProtocol: &anypb.Any{}}}
		got := pol.ResolveForFilterChain(gwv1.HTTPProtocolType, port, false)
		assert.Equal(t, FilterChainResolution{SharedFilterChain: true}, got)
	})

	t.Run("the entry for a port replaces the default, except for client certificate validation", func(t *testing.T) {
		pol := &ListenerPolicyIR{
			defaultPolicy: listenerPolicy{http: http, clientCertificateValidation: clientCert},
			perPortPolicy: map[uint32]listenerPolicy{port: {perConnectionBufferLimitBytes: new(uint32(4096))}},
		}
		got := pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true)
		assert.Equal(t, []string{"perConnectionBufferLimitBytes"}, got.NotApplied)
		resolved, ok := got.Policy.(*ListenerPolicyIR)
		require.True(t, ok, "client certificate validation, set in the default, applies on every port")
		assert.Nil(t, resolved.perPortPolicy[port].perConnectionBufferLimitBytes)
		assert.Equal(t, http, resolved.defaultPolicy.http, "the default stays, for the merge with other policies")
		assert.Equal(t, uint32(4096), *pol.perPortPolicy[port].perConnectionBufferLimitBytes, "the policy is not changed")

		got = pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, 9443, true)
		assert.Empty(t, got.NotApplied, "a port without an entry uses the default")
	})

	t.Run("a policy with no setting for the port applies nothing and leaves nothing out", func(t *testing.T) {
		pol := &ListenerPolicyIR{perPortPolicy: map[uint32]listenerPolicy{8080: {http: http}}}
		assert.Equal(t, FilterChainResolution{}, pol.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true))
	})

	var none *ListenerPolicyIR
	assert.Equal(t, FilterChainResolution{}, none.ResolveForFilterChain(gwv1.HTTPSProtocolType, port, true))
}
