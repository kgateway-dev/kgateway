package listenerpolicy

import (
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	envoy_tls_inspector "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/listener/tls_inspector/v3"
	"github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func tlsChain(name string) *envoylistenerv3.FilterChain {
	return &envoylistenerv3.FilterChain{Name: name, TransportSocket: &envoycorev3.TransportSocket{Name: "envoy.transport_sockets.tls"}}
}

func plainChain(name string) *envoylistenerv3.FilterChain {
	return &envoylistenerv3.FilterChain{Name: name}
}

func tcpListener(chains ...*envoylistenerv3.FilterChain) *envoylistenerv3.Listener {
	return &envoylistenerv3.Listener{
		Name: "listener~443",
		Address: &envoycorev3.Address{Address: &envoycorev3.Address_SocketAddress{SocketAddress: &envoycorev3.SocketAddress{
			Protocol: envoycorev3.SocketAddress_TCP, Address: "::", PortSpecifier: &envoycorev3.SocketAddress_PortValue{PortValue: 443},
		}}},
		FilterChains: chains,
	}
}

func inspectorFilter(t *testing.T, inspector *envoy_tls_inspector.TlsInspector) *envoylistenerv3.ListenerFilter {
	t.Helper()
	cfg, err := utils.MessageToAny(inspector)
	require.NoError(t, err)
	return &envoylistenerv3.ListenerFilter{Name: wellknown.TLSInspector, ConfigType: &envoylistenerv3.ListenerFilter_TypedConfig{TypedConfig: cfg}}
}

// inspectors returns every TLS inspector on the listener, decoded.
func inspectors(t *testing.T, l *envoylistenerv3.Listener) []*envoy_tls_inspector.TlsInspector {
	t.Helper()
	var out []*envoy_tls_inspector.TlsInspector
	for _, lf := range l.GetListenerFilters() {
		if lf.GetName() != wellknown.TLSInspector {
			continue
		}
		inspector := &envoy_tls_inspector.TlsInspector{}
		require.NoError(t, lf.GetTypedConfig().UnmarshalTo(inspector))
		out = append(out, inspector)
	}
	return out
}

func wantFingerprints(ja4, ja3 bool) *envoy_tls_inspector.TlsInspector {
	return convertTLSFingerprinting(&kgateway.TLSFingerprintingConfig{JA4: &ja4, JA3: &ja3})
}

func TestApplyTLSFingerprinting(t *testing.T) {
	t.Run("adds an inspector to a TLS chain without one", func(t *testing.T) {
		l := tcpListener(tlsChain("https"))
		applyTLSFingerprinting(l, "https", wantFingerprints(true, false))
		got := inspectors(t, l)
		require.Len(t, got, 1)
		assert.True(t, got[0].GetEnableJa4Fingerprinting().GetValue())
		assert.Nil(t, got[0].GetEnableJa3Fingerprinting(), "JA3 stays unset when the policy does not enable it")
	})

	t.Run("adds the inspector after the PROXY protocol filter", func(t *testing.T) {
		l := tcpListener(tlsChain("https"))
		l.ListenerFilters = []*envoylistenerv3.ListenerFilter{{Name: wellknown.ProxyProtocol}}
		applyTLSFingerprinting(l, "https", wantFingerprints(true, false))
		require.Len(t, l.GetListenerFilters(), 2)
		assert.Equal(t, wellknown.ProxyProtocol, l.GetListenerFilters()[0].GetName())
		assert.Equal(t, wellknown.TLSInspector, l.GetListenerFilters()[1].GetName())
	})

	t.Run("sets fingerprints on an existing inspector without adding another", func(t *testing.T) {
		l := tcpListener(tlsChain("https"))
		l.ListenerFilters = []*envoylistenerv3.ListenerFilter{inspectorFilter(t, &envoy_tls_inspector.TlsInspector{})}
		applyTLSFingerprinting(l, "https", wantFingerprints(true, true))
		got := inspectors(t, l)
		require.Len(t, got, 1)
		assert.True(t, got[0].GetEnableJa4Fingerprinting().GetValue())
		assert.True(t, got[0].GetEnableJa3Fingerprinting().GetValue())
	})

	t.Run("keeps fingerprints enabled by another chain on the same listener", func(t *testing.T) {
		l := tcpListener(tlsChain("a"), tlsChain("b"))
		applyTLSFingerprinting(l, "a", wantFingerprints(true, false))
		applyTLSFingerprinting(l, "b", wantFingerprints(false, true))
		applyTLSFingerprinting(l, "b", wantFingerprints(false, false))
		got := inspectors(t, l)
		require.Len(t, got, 1, "repeated calls must not add a second inspector")
		assert.True(t, got[0].GetEnableJa4Fingerprinting().GetValue(), "chain a enabled JA4")
		assert.True(t, got[0].GetEnableJa3Fingerprinting().GetValue(), "chain b enabled JA3")
	})

	t.Run("does not add an inspector to a plaintext chain", func(t *testing.T) {
		l := tcpListener(plainChain("http"))
		applyTLSFingerprinting(l, "http", wantFingerprints(true, true))
		assert.Empty(t, l.GetListenerFilters())
	})

	t.Run("does not add an inspector for a plaintext chain next to a TLS chain", func(t *testing.T) {
		l := tcpListener(plainChain("http"), tlsChain("https"))
		applyTLSFingerprinting(l, "http", wantFingerprints(true, false))
		assert.Empty(t, l.GetListenerFilters())
	})

	t.Run("does nothing when no fingerprint is enabled", func(t *testing.T) {
		l := tcpListener(tlsChain("https"))
		applyTLSFingerprinting(l, "https", wantFingerprints(false, false))
		assert.Empty(t, l.GetListenerFilters())
	})

	t.Run("does nothing on a UDP listener", func(t *testing.T) {
		l := tcpListener(tlsChain("quic"))
		l.Address.GetSocketAddress().Protocol = envoycorev3.SocketAddress_UDP
		applyTLSFingerprinting(l, "quic", wantFingerprints(true, true))
		assert.Empty(t, l.GetListenerFilters())
	})

	t.Run("JA3 alone leaves JA4 unset", func(t *testing.T) {
		l := tcpListener(tlsChain("https"))
		applyTLSFingerprinting(l, "https", wantFingerprints(false, true))
		got := inspectors(t, l)
		require.Len(t, got, 1)
		assert.True(t, got[0].GetEnableJa3Fingerprinting().GetValue())
		assert.Nil(t, got[0].GetEnableJa4Fingerprinting())
	})

	t.Run("finds an existing inspector after other listener filters", func(t *testing.T) {
		// PROXY protocol on a listener that matches on SNI puts the inspector second. The custom
		// filter sorts after the inspector by name, so only an exact name match may select it.
		l := tcpListener(tlsChain("https"))
		l.ListenerFilters = []*envoylistenerv3.ListenerFilter{
			{Name: wellknown.ProxyProtocol},
			{Name: "envoy.filters.listener.x_custom"},
			inspectorFilter(t, &envoy_tls_inspector.TlsInspector{}),
		}
		applyTLSFingerprinting(l, "https", wantFingerprints(true, false))
		got := inspectors(t, l)
		require.Len(t, got, 1, "the existing inspector must be reused")
		assert.True(t, got[0].GetEnableJa4Fingerprinting().GetValue())
		assert.Len(t, l.GetListenerFilters(), 3)
	})

	t.Run("adds an inspector for a TLS chain that is not the first chain", func(t *testing.T) {
		l := tcpListener(plainChain("a"), tlsChain("b"))
		applyTLSFingerprinting(l, "b", wantFingerprints(true, false))
		assert.Len(t, inspectors(t, l), 1)
	})

	t.Run("does not add an inspector for a plaintext chain after a TLS chain", func(t *testing.T) {
		l := tcpListener(tlsChain("a"), plainChain("b"))
		applyTLSFingerprinting(l, "b", wantFingerprints(true, false))
		assert.Empty(t, l.GetListenerFilters())
	})

	t.Run("an empty chain name considers every chain", func(t *testing.T) {
		l := tcpListener(plainChain("a"), tlsChain("b"))
		applyTLSFingerprinting(l, "", wantFingerprints(true, false))
		assert.Len(t, inspectors(t, l), 1)
	})

	t.Run("leaves an inspector it cannot decode untouched", func(t *testing.T) {
		cfg, err := utils.MessageToAny(wrapperspb.String("not an inspector"))
		require.NoError(t, err)
		malformed := &envoylistenerv3.ListenerFilter{Name: wellknown.TLSInspector, ConfigType: &envoylistenerv3.ListenerFilter_TypedConfig{TypedConfig: cfg}}
		l := tcpListener(tlsChain("https"))
		l.ListenerFilters = []*envoylistenerv3.ListenerFilter{proto.Clone(malformed).(*envoylistenerv3.ListenerFilter)}
		applyTLSFingerprinting(l, "https", wantFingerprints(true, true))
		require.Len(t, l.GetListenerFilters(), 1, "no second inspector")
		assert.True(t, proto.Equal(malformed, l.GetListenerFilters()[0]), "the undecodable config is not replaced")
	})
}

func TestApplyPostListenerTLSFingerprinting(t *testing.T) {
	timeout := durationpb.New(7 * time.Second)
	pol := &ListenerPolicyIR{defaultPolicy: listenerPolicy{
		transportSocketConnectTimeout: timeout,
		tlsInspector:                  wantFingerprints(true, false),
	}}
	pass := &listenerPolicyPluginGwPass{}

	l := tcpListener(tlsChain("a"), tlsChain("b"), tlsChain("c"))
	pass.ApplyPostListener(&ir.ListenerContext{Port: 443, Policy: pol, FilterChainName: "b"}, l)
	assert.Nil(t, l.GetFilterChains()[0].GetTransportSocketConnectTimeout(), "chain a is not targeted")
	assert.True(t, proto.Equal(timeout, l.GetFilterChains()[1].GetTransportSocketConnectTimeout()), "chain b is targeted")
	assert.Nil(t, l.GetFilterChains()[2].GetTransportSocketConnectTimeout(), "chain c is not targeted")
	got := inspectors(t, l)
	require.Len(t, got, 1)
	assert.True(t, got[0].GetEnableJa4Fingerprinting().GetValue())

	all := tcpListener(tlsChain("a"), tlsChain("b"))
	pass.ApplyPostListener(&ir.ListenerContext{Port: 443, Policy: pol}, all)
	for _, fc := range all.GetFilterChains() {
		assert.True(t, proto.Equal(timeout, fc.GetTransportSocketConnectTimeout()), "an empty chain name targets every chain")
	}

	untouched := tcpListener(tlsChain("a"))
	pass.ApplyPostListener(&ir.ListenerContext{Port: 443, Policy: &ListenerPolicyIR{}, FilterChainName: "a"}, untouched)
	assert.Empty(t, untouched.GetListenerFilters())
	assert.Nil(t, untouched.GetFilterChains()[0].GetTransportSocketConnectTimeout())
}

func TestMergeTLSFingerprinting(t *testing.T) {
	high := &ListenerPolicyIR{defaultPolicy: listenerPolicy{tlsInspector: wantFingerprints(true, false)}}
	low := &ListenerPolicyIR{defaultPolicy: listenerPolicy{tlsInspector: wantFingerprints(false, true)}}

	merged := mergeListenerPolicyAtts(listenerPolicyAtt("high", 1, high), listenerPolicyAtt("low", 0, low))
	cfg := (&listenerPolicyPluginGwPass{}).getPolicy(merged.PolicyIr, 443)
	assert.True(t, proto.Equal(wantFingerprints(true, false), cfg.tlsInspector), "the higher priority policy wins")
	assert.ElementsMatch(t, []string{listenerPolicyAtt("high", 0, nil).PolicyRef.ID()}, merged.MergeOrigins.Get("default.tlsFingerprinting"))

	onlyLow := mergeListenerPolicyAtts(listenerPolicyAtt("other", 1, &ListenerPolicyIR{}), listenerPolicyAtt("low", 0, low))
	cfg = (&listenerPolicyPluginGwPass{}).getPolicy(onlyLow.PolicyIr, 443)
	assert.True(t, proto.Equal(wantFingerprints(false, true), cfg.tlsInspector), "a lower priority policy fills an unset field")
}

func TestConvertTLSFingerprinting(t *testing.T) {
	assert.Nil(t, convertTLSFingerprinting(nil))

	got := convertTLSFingerprinting(&kgateway.TLSFingerprintingConfig{JA4: new(true)})
	assert.True(t, got.GetEnableJa4Fingerprinting().GetValue())
	assert.Nil(t, got.GetEnableJa3Fingerprinting())

	got = convertTLSFingerprinting(&kgateway.TLSFingerprintingConfig{JA3: new(false)})
	assert.Equal(t, wrapperspb.Bool(false), got.GetEnableJa3Fingerprinting(), "an explicit false is kept so it can override a merged true")
}

func TestListenerPolicyEqualsTLSFingerprinting(t *testing.T) {
	ja4 := listenerPolicy{tlsInspector: wantFingerprints(true, false)}
	assert.True(t, ja4.Equals(listenerPolicy{tlsInspector: wantFingerprints(true, false)}))
	assert.False(t, ja4.Equals(listenerPolicy{tlsInspector: wantFingerprints(false, true)}))
	assert.False(t, ja4.Equals(listenerPolicy{}))
	assert.False(t, listenerPolicy{}.Equals(ja4))
}
