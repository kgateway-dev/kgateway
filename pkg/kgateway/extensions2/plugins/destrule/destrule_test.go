package destrule

import (
	"context"
	"fmt"
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/api/networking/v1alpha3"
	typev1beta1 "istio.io/api/type/v1beta1"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/endpoints"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	proxyNs  = "ns"
	otherNs  = "other-ns"
	globalNs = "global-ns"
)

// scopedRule builds a rule for drHost whose outlier threshold and failover
// target identify it in the translated output.
func scopedRule(ns, name string, created int64, threshold uint32, exportTo ...string) DestinationRuleWrapper {
	r := destRule(name, &v1alpha3.TrafficPolicy{
		OutlierDetection: &v1alpha3.OutlierDetection{Consecutive_5XxErrors: wrapperspb.UInt32(threshold)},
		LoadBalancer: &v1alpha3.LoadBalancerSettings{
			LocalityLbSetting: &v1alpha3.LocalityLoadBalancerSetting{
				Failover: []*v1alpha3.LocalityLoadBalancerSetting_Failover{{From: "from", To: name}},
			},
		},
	})
	r.Namespace = ns
	r.UID = types.UID(ns + "/" + name)
	r.CreationTimestamp = metav1.Unix(created, 0)
	r.Spec.ExportTo = exportTo
	return r
}

func withSelector(r DestinationRuleWrapper, labels map[string]string) DestinationRuleWrapper {
	r.Spec.WorkloadSelector = &typev1beta1.WorkloadSelector{MatchLabels: labels}
	return r
}

func TestFetchDestRulesFor_Precedence(t *testing.T) {
	global := scopedRule(globalNs, "global", 1000, 99)
	podLabels := map[string]string{"app": "gw"}

	tests := []struct {
		name     string
		clientNs string
		rules    []DestinationRuleWrapper
		want     string
	}{
		{
			name:     "local rule exported to . beats an older global rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 2000, 3, ".")},
			want:     "ns/local",
		},
		{
			name:     "local rule exported to * beats an older global rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 2000, 3, "*")},
			want:     "ns/local",
		},
		{
			name:     "local rule exported to its namespace by name beats an older global rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 2000, 3, proxyNs)},
			want:     "ns/local",
		},
		{
			name:     "local rule without exportTo beats an older global rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 2000, 3)},
			want:     "ns/local",
		},
		{
			name:     "local rule exported only elsewhere is not visible",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 500, 3, otherNs)},
			want:     "global-ns/global",
		},
		{
			name:     "private rule does not reach clients in other namespaces",
			clientNs: otherNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(proxyNs, "local", 500, 3, ".")},
			want:     "global-ns/global",
		},
		{
			name:     "local rule with a matching workload selector wins",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, withSelector(scopedRule(proxyNs, "local", 2000, 3, "."), podLabels)},
			want:     "ns/local",
		},
		{
			name:     "local rule selecting other workloads falls back to the global rule",
			clientNs: proxyNs,
			rules: []DestinationRuleWrapper{
				global,
				withSelector(scopedRule(proxyNs, "local", 2000, 3, "."), map[string]string{"app": "other"}),
			},
			want: "global-ns/global",
		},
		{
			name:     "oldest local rule wins",
			clientNs: proxyNs,
			rules: []DestinationRuleWrapper{
				global,
				scopedRule(proxyNs, "a-newer", 3000, 4, "."),
				scopedRule(proxyNs, "b-older", 2000, 3, "*"),
			},
			want: "ns/b-older",
		},
		{
			name:     "older global rule beats a rule another namespace exports to the client",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(otherNs, "targeted", 2000, 3, proxyNs)},
			want:     "global-ns/global",
		},
		{
			name:     "older rule another namespace exports to the client beats a global rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{global, scopedRule(otherNs, "targeted", 500, 3, proxyNs)},
			want:     "other-ns/targeted",
		},
		{
			name:     "equal ages resolve by name",
			clientNs: proxyNs,
			rules: []DestinationRuleWrapper{
				scopedRule(proxyNs, "c", 2000, 5, "."),
				scopedRule(proxyNs, "a", 2000, 3, "."),
				scopedRule(proxyNs, "b", 2000, 4, "."),
			},
			want: "ns/a",
		},
		{
			name:     "equal ages across namespaces resolve by namespace first",
			clientNs: proxyNs,
			rules: []DestinationRuleWrapper{
				scopedRule("z-ns", "a", 1000, 3),
				scopedRule("a-ns", "z", 1000, 4),
			},
			want: "a-ns/z",
		},
		{
			name:     "no visible rule",
			clientNs: proxyNs,
			rules:    []DestinationRuleWrapper{scopedRule(otherNs, "private", 1000, 3, ".")},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDestrulePlugin(t, tc.rules...)
			// Index lookups return rules in map order, so repeat the selection to
			// catch a result that depends on it.
			for range 50 {
				got := d.destinationRulesIndex.FetchDestRulesFor(krt.TestingDummyContext{}, tc.clientNs, drHost, podLabels)
				if tc.want == "" {
					require.Nil(t, got, "no rule is visible to the client")
					continue
				}
				require.NotNil(t, got, "a rule is visible to the client")
				require.Equal(t, tc.want, got.ResourceName())
			}
		})
	}
}

// recordingEditor captures the priority info processEndpoints sets.
type recordingEditor struct {
	endpoints.EndpointInputsEditor
	priority *endpoints.PriorityInfo
}

func (e *recordingEditor) Hostname() string                          { return drHost }
func (e *recordingEditor) Port() uint32                              { return 80 }
func (e *recordingEditor) SetPriorityInfo(p *endpoints.PriorityInfo) { e.priority = p }

// TestLocalRuleOverridesGlobalRuleDynamically drives both per-client hooks
// through KRT. A client served by a global rule must still depend on rules
// scoped to its own namespace, or adding one never reruns the client.
func TestLocalRuleOverridesGlobalRuleDynamically(t *testing.T) {
	hooks := map[string]func(d *destrulePlugin, kctx krt.HandlerContext, ucc ir.UniquelyConnectedClient) string{
		"cluster overlay": func(d *destrulePlugin, kctx krt.HandlerContext, ucc ir.UniquelyConnectedClient) string {
			overlay := d.clusterOverlay(kctx, context.Background(), ucc, drBackend())
			if overlay == nil {
				return "none"
			}
			out := &envoyclusterv3.Cluster{}
			overlay.Mutate(out)
			switch v := out.GetOutlierDetection().GetConsecutive_5Xx().GetValue(); v {
			case 99:
				return "global"
			case 3:
				return "local"
			default:
				return fmt.Sprintf("unexpected threshold %d", v)
			}
		},
		"endpoints": func(d *destrulePlugin, kctx krt.HandlerContext, ucc ir.UniquelyConnectedClient) string {
			editor := &recordingEditor{}
			d.processEndpoints(kctx, context.Background(), ucc, editor)
			if editor.priority == nil {
				return "none"
			}
			return editor.priority.Failover[0].GetTo()
		},
	}

	for name, hook := range hooks {
		t.Run(name, func(t *testing.T) {
			stop := krt.WithStop(t.Context().Done())
			global := scopedRule(globalNs, "global", 1000, 99)
			local := scopedRule(proxyNs, "local", 2000, 3, ".")

			rules := krt.NewMutableCollection(nil, []DestinationRuleWrapper{global}, stop)
			d := &destrulePlugin{destinationRulesIndex: NewDestRuleIndexFromCollection(rules.AsCollection())}
			clients := krt.NewStaticCollection(nil, []ir.UniquelyConnectedClient{
				ir.NewUniquelyConnectedClient("role", proxyNs, nil, ir.PodLocality{}),
				ir.NewUniquelyConnectedClient("role", otherNs, nil, ir.PodLocality{}),
			}, stop)
			results := krt.NewCollection(clients, func(kctx krt.HandlerContext, ucc ir.UniquelyConnectedClient) *string {
				return new(ucc.Namespace + "=" + hook(d, kctx, ucc))
			}, stop)

			requireResults := func(step, inProxyNs, inOtherNs string) {
				t.Helper()
				want := []string{proxyNs + "=" + inProxyNs, otherNs + "=" + inOtherNs}
				require.EventuallyWithT(t, func(c *assert.CollectT) {
					assert.ElementsMatch(c, want, results.List())
				}, 5*time.Second, 10*time.Millisecond, step)
			}

			requireResults("only the global rule exists", "global", "global")
			rules.UpdateObject(local)
			requireResults("adding a local rule overrides the global rule in its namespace only", "local", "global")
			rules.DeleteObject(local.ResourceName())
			requireResults("deleting the local rule restores the global rule", "global", "global")
			rules.UpdateObject(local)
			requireResults("the local rule overrides the global rule again", "local", "global")
			rules.DeleteObject(global.ResourceName())
			requireResults("deleting the global rule leaves the local rule in place", "local", "none")
		})
	}
}
