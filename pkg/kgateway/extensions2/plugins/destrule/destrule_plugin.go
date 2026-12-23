package destrule

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	envoy_type_v3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/api/networking/v1alpha3"
	"istio.io/istio/pkg/config/schema/gvr"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/endpoints"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	ExtensionName = "Destrule"
)

func NewPlugin(ctx context.Context, commoncol *collections.CommonCollections) sdk.Plugin {
	if !commoncol.Settings.EnableIstioIntegration {
		// TODO: should this be a standalone flag specific to DR?
		// don't add support for destination rules if istio integration is not enabled
		return sdk.Plugin{}
	}

	gk := schema.GroupKind{
		Group: gvr.DestinationRule.Group,
		Kind:  "DestinationRule",
	}
	d := &destrulePlugin{
		destinationRulesIndex: NewDestRuleIndex(commoncol.Client, &commoncol.KrtOpts),
	}
	return sdk.Plugin{
		ContributesPolicies: map[schema.GroupKind]sdk.PolicyPlugin{
			gk: d.policyPlugin(),
		},
	}
}

type destrulePlugin struct {
	destinationRulesIndex DestinationRuleIndex
}

// policyPlugin is the registration NewPlugin contributes. Tests check the
// overlay against the inputs hash registered beside it, so both come from here.
func (d *destrulePlugin) policyPlugin() sdk.PolicyPlugin {
	return sdk.PolicyPlugin{
		Name:                       "destrule",
		PerClientClusterOverlay:    d.clusterOverlay,
		OverlayInputsHash:          d.overlayInputsHash,
		PerClientEditEndpoints:     d.processEndpoints,
		PerClientEndpointsMayApply: d.endpointsMayApply,
	}
}

// overlayInputsHash declares what clusterOverlay reads from the backend: the
// canonical hostname, which selects the rules, and the port, which selects the
// port-level traffic policy within the chosen rule. The rules themselves are
// fetched, so KRT reruns the client when one changes.
func (d *destrulePlugin) overlayInputsHash(in ir.BackendObjectIR) uint64 {
	hasher := fnv.New64a()
	utils.HashStringField(hasher, in.CanonicalHostname)
	utils.HashUint64(hasher, uint64(in.GetPort())) //nolint:gosec // G115: a port number is never negative
	return hasher.Sum64()
}

// endpointsMayApply reports whether a DestinationRule names the backend's host.
//
// endpointsMayApply rules a backend out of the per-client endpoint path when no
// DestinationRule names its hostname at all. Which rule applies to a given client
// is decided by the client's namespace and labels, so a backend with a rule for
// its host keeps the per-client build; one with none has its inline CLA built
// once on the shared base. The fetch registers the base's dependency on rules
// for this host, so the first rule to appear moves the backend back.
func (d *destrulePlugin) endpointsMayApply(kctx krt.HandlerContext, in ir.BackendObjectIR) bool {
	return d.destinationRulesIndex.HasRulesForHost(kctx, in.CanonicalHostname)
}

// processEndpoints tries to find a destination rule
// for the backend and if it does, it updates the PriorityInfo on `out`.
func (d *destrulePlugin) processEndpoints(
	kctx krt.HandlerContext,
	ctx context.Context,
	ucc ir.UniquelyConnectedClient,
	out endpoints.EndpointInputsEditor,
) uint64 {
	destrule := d.destinationRulesIndex.FetchDestRulesFor(kctx, ucc.Namespace, out.Hostname(), ucc.Labels)
	if destrule == nil {
		return 0
	}

	trafficPolicy := getTrafficPolicy(destrule, out.Port())
	localityLb := getLocalityLbSetting(trafficPolicy)
	if localityLb == nil {
		return 0
	}

	out.SetPriorityInfo(getPriorityInfoFromDestrule(localityLb))
	hasher := fnv.New64()
	hasher.Write([]byte(destrule.UID))
	hasher.Write(fmt.Appendf(nil, "%v", destrule.Generation))
	return hasher.Sum64()
}

func (d *destrulePlugin) clusterOverlay(kctx krt.HandlerContext, ctx context.Context, ucc ir.UniquelyConnectedClient, in ir.BackendObjectIR) *sdk.ClusterOverlay {
	destrule := d.destinationRulesIndex.FetchDestRulesFor(kctx, ucc.Namespace, in.CanonicalHostname, ucc.Labels)
	if destrule == nil {
		return nil
	}

	trafficPolicy := getTrafficPolicy(destrule, uint32(in.GetPort())) //nolint:gosec // G115: BackendObjectIR port is int32 representing a port number, always in valid range
	outlier := trafficPolicy.GetOutlierDetection()
	tcpKeepalive := trafficPolicy.GetConnectionPool().GetTcp().GetTcpKeepalive()
	// Each setting applies on its own. Locality failover needs outlier
	// detection to ever move traffic, so the locality LB config stays tied
	// to it; TCP keepalive does not depend on either.
	if outlier == nil && tcpKeepalive == nil {
		return nil
	}

	return &sdk.ClusterOverlay{
		Mutate: func(outCluster *envoyclusterv3.Cluster) {
			if outlier != nil {
				applyLocalityLbConfig(trafficPolicy, outCluster)
				applyOutlierDetection(outlier, outCluster)
			}
			if tcpKeepalive != nil {
				applyTCPKeepalive(tcpKeepalive, outCluster)
			}
		},
	}
}

func applyLocalityLbConfig(trafficPolicy *v1alpha3.TrafficPolicy, outCluster *envoyclusterv3.Cluster) {
	// A preceding waypoint overlay may have replaced EDS with an unweighted
	// service VIP. Do not reintroduce locality weighting on that final inline
	// assignment. STATIC backends with actual locality weights still use it.
	if outCluster.GetType() == envoyclusterv3.Cluster_STATIC && outCluster.GetLoadAssignment() != nil &&
		!slices.ContainsFunc(outCluster.GetLoadAssignment().GetEndpoints(), func(ep *envoyendpointv3.LocalityLbEndpoints) bool {
			return ep.GetLoadBalancingWeight().GetValue() > 0
		}) {
		return
	}
	if getLocalityLbSetting(trafficPolicy) == nil {
		return
	}

	if outCluster.GetCommonLbConfig() == nil {
		outCluster.CommonLbConfig = &envoyclusterv3.Cluster_CommonLbConfig{}
	}
	outCluster.GetCommonLbConfig().LocalityConfigSpecifier = &envoyclusterv3.Cluster_CommonLbConfig_LocalityWeightedLbConfig_{
		LocalityWeightedLbConfig: &envoyclusterv3.Cluster_CommonLbConfig_LocalityWeightedLbConfig{},
	}
}

func applyOutlierDetection(outlier *v1alpha3.OutlierDetection, outCluster *envoyclusterv3.Cluster) {
	out := &envoyclusterv3.OutlierDetection{
		Consecutive_5Xx:  outlier.GetConsecutive_5XxErrors(),
		Interval:         outlier.GetInterval(),
		BaseEjectionTime: outlier.GetBaseEjectionTime(),
	}

	if e := outlier.GetConsecutiveGatewayErrors(); e != nil {
		v := e.GetValue()
		out.ConsecutiveGatewayFailure = &wrapperspb.UInt32Value{Value: v}
		if v > 0 {
			v = 100
		}
		out.EnforcingConsecutiveGatewayFailure = &wrapperspb.UInt32Value{Value: v}
	}

	if outlier.GetMaxEjectionPercent() > 0 {
		out.MaxEjectionPercent = &wrapperspb.UInt32Value{Value: uint32(outlier.GetMaxEjectionPercent())} //nolint:gosec // G115: MaxEjectionPercent is a percentage value (0-100), safe for uint32
	}

	if outlier.GetSplitExternalLocalOriginErrors() {
		out.SplitExternalLocalOriginErrors = true
		if outlier.GetConsecutiveLocalOriginFailures().GetValue() > 0 {
			out.ConsecutiveLocalOriginFailure = &wrapperspb.UInt32Value{Value: outlier.GetConsecutiveLocalOriginFailures().Value}
			out.EnforcingConsecutiveLocalOriginFailure = &wrapperspb.UInt32Value{Value: 100}
		}
		// SuccessRate based outlier detection should be disabled.
		out.EnforcingLocalOriginSuccessRate = &wrapperspb.UInt32Value{Value: 0}
	}

	minHealthPercent := outlier.GetMinHealthPercent()
	if minHealthPercent >= 0 {
		if outCluster.GetCommonLbConfig() == nil {
			outCluster.CommonLbConfig = &envoyclusterv3.Cluster_CommonLbConfig{}
		}
		outCluster.GetCommonLbConfig().HealthyPanicThreshold = &envoy_type_v3.Percent{Value: float64(minHealthPercent)}
	}

	outCluster.OutlierDetection = out
}

func applyTCPKeepalive(tcpKeepalive *v1alpha3.ConnectionPoolSettings_TCPSettings_TcpKeepalive, outCluster *envoyclusterv3.Cluster) {
	if outCluster.GetUpstreamConnectionOptions() == nil {
		outCluster.UpstreamConnectionOptions = &envoyclusterv3.UpstreamConnectionOptions{}
	}
	if outCluster.GetUpstreamConnectionOptions().GetTcpKeepalive() == nil {
		outCluster.GetUpstreamConnectionOptions().TcpKeepalive = &envoycorev3.TcpKeepalive{}
	}

	if tcpKeepalive.GetTime() != nil {
		outCluster.GetUpstreamConnectionOptions().GetTcpKeepalive().KeepaliveTime = &wrapperspb.UInt32Value{Value: keepaliveSeconds(tcpKeepalive.GetTime())}
	}
	if tcpKeepalive.GetInterval() != nil {
		outCluster.GetUpstreamConnectionOptions().GetTcpKeepalive().KeepaliveInterval = &wrapperspb.UInt32Value{Value: keepaliveSeconds(tcpKeepalive.GetInterval())}
	}
	if tcpKeepalive.GetProbes() > 0 {
		outCluster.GetUpstreamConnectionOptions().GetTcpKeepalive().KeepaliveProbes = &wrapperspb.UInt32Value{Value: uint32(tcpKeepalive.GetProbes())} //nolint:gosec // G115: TCP keepalive probe count, reasonable range for uint32
	}
}

// keepaliveSeconds converts a DestinationRule keepalive duration to the whole
// seconds Envoy takes. A DestinationRule accepts millisecond precision, so a
// positive duration rounds up: truncating would turn 500ms into 0, which is not
// a usable keepalive time or interval. A zero or negative duration stays 0.
func keepaliveSeconds(d *durationpb.Duration) uint32 {
	dur := d.AsDuration()
	if dur <= 0 {
		return 0
	}
	secs := (dur + time.Second - 1) / time.Second
	if secs > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(secs) //nolint:gosec // G115: bounded to [1, MaxUint32] above
}

func getPriorityInfoFromDestrule(localityLb *v1alpha3.LocalityLoadBalancerSetting) *endpoints.PriorityInfo {
	return &endpoints.PriorityInfo{
		FailoverPriority: endpoints.NewPriorities(localityLb.GetFailoverPriority()),
		Failover:         localityLb.GetFailover(),
	}
}
