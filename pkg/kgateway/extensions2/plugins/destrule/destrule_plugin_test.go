package destrule

import (
	"context"
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/overlaytest"
)

const drHost = "reviews.default.svc.cluster.local"

func newDestrulePlugin(t *testing.T, drs ...DestinationRuleWrapper) *destrulePlugin {
	t.Helper()
	col := krt.NewStaticCollection(nil, drs)
	return &destrulePlugin{
		destinationRulesIndex: DestinationRuleIndex{
			Destrules:  col,
			ByHostname: newDestruleIndex(col),
			ByHost:     newDestruleHostIndex(col),
		},
	}
}

func destRule(name string, tp *v1alpha3.TrafficPolicy) DestinationRuleWrapper {
	return DestinationRuleWrapper{
		DestinationRule: &networkingclient.DestinationRule{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec: v1alpha3.DestinationRule{
				Host:          drHost,
				TrafficPolicy: tp,
			},
		},
	}
}

func drBackend() ir.BackendObjectIR {
	b := ir.NewBackendObjectIR(ir.ObjectSource{Group: "", Kind: "Service", Namespace: "ns", Name: "reviews"}, 80, "", "")
	b.CanonicalHostname = drHost
	return b
}

// TestClusterOverlay_NilWhenNoDestinationRule: the self-gating overlay must
// return nil when no destination rule matches the backend, so no per-client
// delta is materialized. This is the dominant path the sparseness relies on.
func TestClusterOverlay_NilWhenNoDestinationRule(t *testing.T) {
	d := newDestrulePlugin(t) // no destination rules at all
	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{})

	got := d.clusterOverlay(krt.TestingDummyContext{}, context.Background(), ucc, drBackend())
	assert.Nil(t, got, "no matching destination rule must yield no overlay")
}

// TestClusterOverlay_NilWhenNothingApplies: a matching destination rule that
// sets none of the cluster-level settings the overlay writes must still return
// nil, so the backend stays on the shared base. Locality settings reach the
// cluster only alongside outlier detection; on their own they affect endpoint
// prioritization, not the cluster overlay.
func TestClusterOverlay_NilWhenNothingApplies(t *testing.T) {
	d := newDestrulePlugin(t, destRule("dr", &v1alpha3.TrafficPolicy{
		LoadBalancer: &v1alpha3.LoadBalancerSettings{
			LocalityLbSetting: &v1alpha3.LocalityLoadBalancerSetting{},
		},
		ConnectionPool: &v1alpha3.ConnectionPoolSettings{
			Tcp: &v1alpha3.ConnectionPoolSettings_TCPSettings{MaxConnections: 10},
		},
	}))
	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{})

	got := d.clusterOverlay(krt.TestingDummyContext{}, context.Background(), ucc, drBackend())
	assert.Nil(t, got, "destination rule without outlier detection or TCP keepalive must yield no cluster overlay")
}

// TestClusterOverlay_AppliesTCPKeepaliveWithoutOutlierDetection: TCP keepalive
// applies on its own. A rule that sets only keepalive must produce an overlay
// that writes it, and must leave outlier detection and locality LB config alone.
func TestClusterOverlay_AppliesTCPKeepaliveWithoutOutlierDetection(t *testing.T) {
	d := newDestrulePlugin(t, destRule("dr", &v1alpha3.TrafficPolicy{
		LoadBalancer: &v1alpha3.LoadBalancerSettings{
			LocalityLbSetting: &v1alpha3.LocalityLoadBalancerSetting{},
		},
		ConnectionPool: &v1alpha3.ConnectionPoolSettings{
			Tcp: &v1alpha3.ConnectionPoolSettings_TCPSettings{
				TcpKeepalive: &v1alpha3.ConnectionPoolSettings_TCPSettings_TcpKeepalive{
					Time:     durationpb.New(44 * time.Second),
					Interval: durationpb.New(55 * time.Second),
					Probes:   6,
				},
			},
		},
	}))
	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{})

	got := d.clusterOverlay(krt.TestingDummyContext{}, context.Background(), ucc, drBackend())
	require.NotNil(t, got, "destination rule with only TCP keepalive must produce an overlay")
	require.NotNil(t, got.Mutate)

	out := &envoyclusterv3.Cluster{Name: "reviews"}
	got.Mutate(out)
	ka := out.GetUpstreamConnectionOptions().GetTcpKeepalive()
	require.NotNil(t, ka, "overlay must apply TCP keepalive to the cluster")
	assert.Equal(t, uint32(44), ka.GetKeepaliveTime().GetValue())
	assert.Equal(t, uint32(55), ka.GetKeepaliveInterval().GetValue())
	assert.Equal(t, uint32(6), ka.GetKeepaliveProbes().GetValue())
	assert.Nil(t, out.GetOutlierDetection(), "no outlier detection was configured")
	assert.Nil(t, out.GetCommonLbConfig(), "locality LB config applies only alongside outlier detection")
}

// TestClusterOverlay_AppliesOutlierDetection: a matching destination rule with
// outlier detection must return an overlay that writes OutlierDetection onto the
// cluster. This confirms the positive path and that Mutate produces the expected
// mutation.
func TestClusterOverlay_AppliesOutlierDetection(t *testing.T) {
	d := newDestrulePlugin(t, destRule("dr", &v1alpha3.TrafficPolicy{
		OutlierDetection: &v1alpha3.OutlierDetection{
			Consecutive_5XxErrors: &wrapperspb.UInt32Value{Value: 5},
		},
	}))
	ucc := ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{})

	got := d.clusterOverlay(krt.TestingDummyContext{}, context.Background(), ucc, drBackend())
	require.NotNil(t, got, "matching destination rule with outlier detection must produce an overlay")
	require.NotNil(t, got.Mutate)

	out := &envoyclusterv3.Cluster{Name: "reviews"}
	got.Mutate(out)
	assert.NotNil(t, out.GetOutlierDetection(), "overlay must apply outlier detection to the cluster")
	assert.Equal(t, uint32(5), out.GetOutlierDetection().GetConsecutive_5Xx().GetValue())
}

// TestOverlayInputsHash_CoversClusterOverlayInputs checks the declaration the
// plugin registers beside its overlay: every backend field whose change moves
// the overlay's output must move the hash. The rule chosen here has a top-level
// outlier policy and a different one for port 80, so both the hostname (which
// selects the rule) and the port (which selects the policy within it) change
// the output. Labels, annotations and the resourceVersion are the controls: the
// overlay does not read them, and the harness only requires that what changes
// the output is declared.
func TestOverlayInputsHash_CoversClusterOverlayInputs(t *testing.T) {
	topLevel := &v1alpha3.OutlierDetection{Consecutive_5XxErrors: &wrapperspb.UInt32Value{Value: 3}}
	portLevel := &v1alpha3.OutlierDetection{Consecutive_5XxErrors: &wrapperspb.UInt32Value{Value: 7}}
	d := newDestrulePlugin(t, destRule("rule", &v1alpha3.TrafficPolicy{
		OutlierDetection: topLevel,
		PortLevelSettings: []*v1alpha3.TrafficPolicy_PortTrafficPolicy{{
			Port:             &v1alpha3.PortSelector{Number: 80},
			OutlierDetection: portLevel,
		}},
	}))

	backend := drBackend()
	backend.Obj = &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Namespace: "ns", Name: "reviews", UID: "uid", ResourceVersion: "1",
		Labels: map[string]string{"app": "reviews"},
	}}

	overlaytest.AssertInputsHashCoversOverlay(t, overlaytest.Case{
		Plugin:  d.policyPlugin(),
		Backend: backend,
		Clients: []ir.UniquelyConnectedClient{
			ir.NewUniquelyConnectedClient("role", "ns", nil, ir.PodLocality{}),
			ir.NewUniquelyConnectedClient("role", "other-ns", nil, ir.PodLocality{}),
		},
		Mutations: []overlaytest.Mutation{
			{Name: "hostname without a rule", Apply: func(b *ir.BackendObjectIR) {
				b.CanonicalHostname = "ratings.default.svc.cluster.local"
			}},
			{Name: "port without a port-level policy", Apply: func(b *ir.BackendObjectIR) {
				rebuilt := ir.NewBackendObjectIR(b.GetObjectSource(), 8080, "", "")
				rebuilt.CanonicalHostname = b.CanonicalHostname
				rebuilt.Obj = b.Obj
				*b = rebuilt
			}},
			{Name: "app protocol", Apply: func(b *ir.BackendObjectIR) { b.AppProtocol = ir.HTTP2AppProtocol }},
			overlaytest.SetLabel(t, "app", "other"),
			overlaytest.SetAnnotation(t, "meta.helm.sh/release-name", "x"),
			overlaytest.SetResourceVersion(t, "2"),
		},
	})
}

// TestEndpointsMayApply_ByHostname: the predicate rules a backend out of the
// per-client endpoint path only when no rule names its host at all. Namespace
// and exportTo are the client-dependent half and must not narrow it.
func TestEndpointsMayApply_ByHostname(t *testing.T) {
	t.Run("no rules", func(t *testing.T) {
		d := newDestrulePlugin(t)
		assert.False(t, d.endpointsMayApply(krt.TestingDummyContext{}, drBackend()), "no rule for any host rules the backend out")
	})
	t.Run("rule for the host", func(t *testing.T) {
		d := newDestrulePlugin(t, destRule("r", &v1alpha3.TrafficPolicy{}))
		assert.True(t, d.endpointsMayApply(krt.TestingDummyContext{}, drBackend()), "a rule naming the host keeps the per-client path")
	})
	t.Run("rule for another host", func(t *testing.T) {
		other := destRule("r", &v1alpha3.TrafficPolicy{})
		other.Spec.Host = "ratings.default.svc.cluster.local"
		d := newDestrulePlugin(t, other)
		assert.False(t, d.endpointsMayApply(krt.TestingDummyContext{}, drBackend()), "rules for other hosts do not count")
	})
	t.Run("rule exported to one namespace still counts", func(t *testing.T) {
		scoped := destRule("r", &v1alpha3.TrafficPolicy{})
		scoped.Spec.ExportTo = []string{"elsewhere"}
		d := newDestrulePlugin(t, scoped)
		assert.True(t, d.endpointsMayApply(krt.TestingDummyContext{}, drBackend()), "which clients a rule reaches is decided per client, not here")
	})
	t.Run("backend without a hostname", func(t *testing.T) {
		d := newDestrulePlugin(t, destRule("r", &v1alpha3.TrafficPolicy{}))
		b := drBackend()
		b.CanonicalHostname = ""
		assert.False(t, d.endpointsMayApply(krt.TestingDummyContext{}, b), "FetchDestRulesFor never matches an empty host either")
	})
}

// TestApplyTCPKeepalive_RoundsUpToWholeSeconds: Envoy takes keepalive time and
// interval in whole seconds, while a DestinationRule accepts millisecond
// precision. A positive duration rounds up so a subsecond value never becomes
// 0; a zero duration stays 0 and an unset one leaves the field unset.
func TestApplyTCPKeepalive_RoundsUpToWholeSeconds(t *testing.T) {
	cases := []struct {
		name string
		in   *durationpb.Duration
		want *wrapperspb.UInt32Value
	}{
		{name: "unset", in: nil, want: nil},
		{name: "zero", in: durationpb.New(0), want: wrapperspb.UInt32(0)},
		{name: "500ms", in: durationpb.New(500 * time.Millisecond), want: wrapperspb.UInt32(1)},
		{name: "1ms", in: durationpb.New(time.Millisecond), want: wrapperspb.UInt32(1)},
		{name: "1.2s", in: durationpb.New(1200 * time.Millisecond), want: wrapperspb.UInt32(2)},
		{name: "whole seconds", in: durationpb.New(44 * time.Second), want: wrapperspb.UInt32(44)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := &envoyclusterv3.Cluster{}
			applyTCPKeepalive(&v1alpha3.ConnectionPoolSettings_TCPSettings_TcpKeepalive{
				Time:     tc.in,
				Interval: tc.in,
			}, out)
			ka := out.GetUpstreamConnectionOptions().GetTcpKeepalive()
			require.NotNil(t, ka, "a keepalive block must always set tcp_keepalive")
			assert.True(t, proto.Equal(tc.want, ka.GetKeepaliveTime()), "keepalive time: got %v, want %v", ka.GetKeepaliveTime(), tc.want)
			assert.True(t, proto.Equal(tc.want, ka.GetKeepaliveInterval()), "keepalive interval: got %v, want %v", ka.GetKeepaliveInterval(), tc.want)
		})
	}
}
