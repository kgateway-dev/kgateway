package destrule

import (
	"cmp"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"
	"istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/config/schema/gvr"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/kubetypes"

	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	krtpkg "github.com/kgateway-dev/kgateway/v2/pkg/utils/krtutil"
)

type NsWithHostname struct {
	Ns       string
	Hostname string
}

var _ fmt.Stringer = NsWithHostname{}

// needed as index key..
func (n NsWithHostname) String() string {
	return fmt.Sprintf("%s/%s", n.Ns, n.Hostname)
}

type DestinationRuleIndex struct {
	Destrules  krt.Collection[DestinationRuleWrapper]
	ByHostname krt.Index[NsWithHostname, DestinationRuleWrapper]
	// ByHost indexes every rule by its host alone, regardless of namespace or
	// exportTo. It answers the client-free question HasRulesForHost asks.
	ByHost krt.Index[string, DestinationRuleWrapper]
}
type DestinationRuleWrapper struct {
	*networkingclient.DestinationRule
}

// important for FilterSelects below
func (s DestinationRuleWrapper) GetLabelSelector() map[string]string {
	return s.Spec.GetWorkloadSelector().GetMatchLabels()
}

func (c DestinationRuleWrapper) ResourceName() string {
	return krt.Named{Namespace: c.Namespace, Name: c.Name}.ResourceName()
}

func (c DestinationRuleWrapper) String() string {
	return c.ResourceName()
}

var _ krt.Equaler[DestinationRuleWrapper] = new(DestinationRuleWrapper)

func (c DestinationRuleWrapper) Equals(k DestinationRuleWrapper) bool {
	// we only care if the spec changed..
	return proto.Equal(&c.Spec, &k.Spec)
}

func NewDestRuleIndex(istioClient apiclient.Client, krtopts *krtutil.KrtOptions) DestinationRuleIndex {
	destRuleClient := kclient.NewDelayedInformer[*networkingclient.DestinationRule](
		istioClient, gvr.DestinationRule, kubetypes.StandardInformer,
		kclient.Filter{ObjectFilter: istioClient.ObjectFilter()},
	)
	rawDestrules := krt.WrapClient(destRuleClient, krtopts.ToOptions("DestinationRules")...)
	destrules := krt.NewCollection(rawDestrules, func(kctx krt.HandlerContext, dr *networkingclient.DestinationRule) *DestinationRuleWrapper {
		return &DestinationRuleWrapper{dr}
	})
	return NewDestRuleIndexFromCollection(destrules)
}

// NewDestRuleIndexFromCollection builds the index over an existing rule
// collection. Production uses NewDestRuleIndex, which wraps the informer;
// tests that drive rules through a static collection use this so they exercise
// the same indexes and KRT dependency registration as production.
func NewDestRuleIndexFromCollection(destrules krt.Collection[DestinationRuleWrapper]) DestinationRuleIndex {
	return DestinationRuleIndex{
		Destrules:  destrules,
		ByHostname: newDestruleIndex(destrules),
		ByHost:     newDestruleHostIndex(destrules),
	}
}

func newDestruleHostIndex(destRuleCollection krt.Collection[DestinationRuleWrapper]) krt.Index[string, DestinationRuleWrapper] {
	return krtpkg.UnnamedIndex(destRuleCollection, func(d DestinationRuleWrapper) []string {
		return []string{d.Spec.GetHost()}
	})
}

// HasRulesForHost reports whether any DestinationRule names hostname, in any
// namespace and with any exportTo. It is the client-free half of
// FetchDestRulesFor: that lookup also narrows by the client's namespace and
// labels, so a backend with a rule for its host may or may not match a given
// client, but a backend with none matches no client. Hosts are matched exactly,
// as FetchDestRulesFor matches them.
func (d *DestinationRuleIndex) HasRulesForHost(kctx krt.HandlerContext, hostname string) bool {
	if hostname == "" {
		return false
	}
	return len(krt.Fetch(kctx, d.Destrules, krt.FilterIndex(d.ByHost, hostname))) > 0
}

const exportAllNs = "*"

func newDestruleIndex(destRuleCollection krt.Collection[DestinationRuleWrapper]) krt.Index[NsWithHostname, DestinationRuleWrapper] {
	idx := krtpkg.UnnamedIndex(destRuleCollection, func(d DestinationRuleWrapper) []NsWithHostname {
		exportTo := d.Spec.GetExportTo()
		if len(exportTo) == 0 {
			return []NsWithHostname{{
				Ns:       exportAllNs,
				Hostname: d.Spec.GetHost(),
			}}
		}
		var keys []NsWithHostname
		for _, ns := range exportTo {
			if ns == "." {
				ns = d.Namespace
			}
			keys = append(keys, NsWithHostname{
				Ns:       ns,
				Hostname: d.Spec.GetHost(),
			})
		}

		return keys
	})
	return idx
}

// FetchDestRulesFor returns the DestinationRule that applies to a client in
// proxyNs with podLabels for hostname, or nil if there is none. Among the rules
// visible to the client, one defined in the client's own namespace takes
// precedence over one defined elsewhere, whatever its exportTo. Remaining ties
// go to the oldest rule, then to the lowest namespace and name.
func (d *DestinationRuleIndex) FetchDestRulesFor(kctx krt.HandlerContext, proxyNs string, hostname string, podLabels map[string]string) *DestinationRuleWrapper {
	if hostname == "" {
		return nil
	}

	// Always fetch both keys, even when the first one matches. Each fetch
	// registers the KRT dependency that reruns the client when a rule is added
	// under that key, so skipping one leaves the client on a stale rule.
	var destrules []DestinationRuleWrapper
	for _, ns := range []string{proxyNs, exportAllNs} {
		key := NsWithHostname{
			Ns:       ns,
			Hostname: hostname,
		}
		destrules = append(destrules, krt.Fetch(kctx, d.Destrules, krt.FilterIndex(d.ByHostname, key), krt.FilterSelects(podLabels))...)
	}
	if len(destrules) == 0 {
		return nil
	}
	// TODO - we need to merge them.
	selected := slices.MinFunc(destrules, func(i, j DestinationRuleWrapper) int {
		if iLocal, jLocal := i.Namespace == proxyNs, j.Namespace == proxyNs; iLocal != jLocal {
			if iLocal {
				return -1
			}
			return 1
		}
		return cmp.Or(
			i.CreationTimestamp.Time.Compare(j.CreationTimestamp.Time),
			cmp.Compare(i.Namespace, j.Namespace),
			cmp.Compare(i.Name, j.Name),
		)
	})
	return &selected
}

func getLocalityLbSetting(trafficPolicy *v1alpha3.TrafficPolicy) *v1alpha3.LocalityLoadBalancerSetting {
	if trafficPolicy == nil {
		return nil
	}
	localityLb := trafficPolicy.GetLoadBalancer().GetLocalityLbSetting()
	if localityLb != nil {
		if localityLb.GetEnabled() != nil && !localityLb.GetEnabled().Value {
			return nil
		}
	}
	return localityLb
}

func getTrafficPolicy(destrule *DestinationRuleWrapper, port uint32) *v1alpha3.TrafficPolicy {
	trafficPolicy := destrule.Spec.GetTrafficPolicy()
	if trafficPolicy == nil {
		return nil
	}

	for _, portlevel := range trafficPolicy.GetPortLevelSettings() {
		if portlevel.GetPort() != nil {
			if portlevel.GetPort().GetNumber() == port {
				return convertPortLevel(portlevel)
			}
		}
	}
	return trafficPolicy
}

func convertPortLevel(portlevel *v1alpha3.TrafficPolicy_PortTrafficPolicy) *v1alpha3.TrafficPolicy {
	return &v1alpha3.TrafficPolicy{
		ConnectionPool:   portlevel.GetConnectionPool(),
		LoadBalancer:     portlevel.GetLoadBalancer(),
		OutlierDetection: portlevel.GetOutlierDetection(),
		Tls:              portlevel.GetTls(),
	}
}
