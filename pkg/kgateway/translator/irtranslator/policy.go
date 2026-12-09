package irtranslator

import (
	"fmt"
	"slices"
	"strings"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/types/known/structpb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	backendtlspolicyplugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/backendtlspolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

const mergeMetadataKeyPrefix = "merge."

func reportPolicyAcceptanceStatus(
	rp reporter.Reporter,
	ancestorRef gwv1.ParentReference,
	policies ...ir.PolicyAtt,
) {
	for _, policy := range policies {
		if policy.PolicyRef == nil {
			// Not a policy associated with a CR, can't report status on it
			continue
		}

		key := reporter.PolicyKey{
			Group:     policy.PolicyRef.Group,
			Kind:      policy.PolicyRef.Kind,
			Namespace: policy.PolicyRef.Namespace,
			Name:      policy.PolicyRef.Name,
		}
		// Update the initial status
		r := rp.Policy(key, policy.Generation).AncestorRef(ancestorRef)

		if len(policy.Errors) > 0 {
			r.SetCondition(reporter.PolicyCondition{
				Type:               string(shared.PolicyConditionAccepted),
				Status:             metav1.ConditionFalse,
				Reason:             string(shared.PolicyReasonInvalid),
				Message:            policy.FormatErrors(),
				ObservedGeneration: policy.Generation,
			})
			continue
		}

		r.SetCondition(reporter.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             string(shared.PolicyReasonValid),
			Message:            reporter.PolicyAcceptedMsg,
			ObservedGeneration: policy.Generation,
		})
	}
}

func reportPolicyAttachmentStatus(
	rp reporter.Reporter,
	ancestorRef gwv1.ParentReference,
	mergeOrigins ir.MergeOrigins,
	policies ...ir.PolicyAtt,
) {
	for _, policy := range policies {
		// Skip report attach status if there are errors and keep in pending attach status
		if len(policy.Errors) > 0 {
			continue
		}

		if policy.PolicyRef == nil {
			// Not a policy associated with a CR, can't report status on it
			continue
		}

		key := reporter.PolicyKey{
			Group:     policy.PolicyRef.Group,
			Kind:      policy.PolicyRef.Kind,
			Namespace: policy.PolicyRef.Namespace,
			Name:      policy.PolicyRef.Name,
		}
		r := rp.Policy(key, policy.Generation).AncestorRef(ancestorRef)

		if !mergeOrigins.IsSet() {
			// Not a merged policy so this should be a direct attachment
			r.SetAttachmentState(reporter.PolicyAttachmentStateAttached)
			continue
		}

		switch mergeOrigins.GetRefCount(policy.PolicyRef) {
		case ir.MergeOriginsRefCountNone:
			r.SetAttachmentState(reporter.PolicyAttachmentStateOverridden)

		case ir.MergeOriginsRefCountPartial:
			r.SetAttachmentState(reporter.PolicyAttachmentStateMerged)

		case ir.MergeOriginsRefCountAll:
			r.SetAttachmentState(reporter.PolicyAttachmentStateAttached)
		}
	}
}

func addMergeOriginsToFilterMetadata(
	gk schema.GroupKind,
	mergeOrigins ir.MergeOrigins,
	metadata *envoycorev3.Metadata,
) *envoycorev3.Metadata {
	if !mergeOrigins.IsSet() {
		return metadata
	}
	pb := mergeOrigins.ToProtoStruct()
	if metadata == nil {
		metadata = &envoycorev3.Metadata{}
	}
	if metadata.FilterMetadata == nil {
		metadata.FilterMetadata = map[string]*structpb.Struct{}
	}
	metadata.FilterMetadata[mergeMetadataKeyPrefix+gk.String()] = pb
	return metadata
}

const routeSourceMetadataKey = "dev.kgateway.route_source"

// addRouteSourceMetadata sets the dev.kgateway.route_source filter metadata on
// an Envoy route from the originating xRoute IR. Existing metadata is preserved.
func addRouteSourceMetadata(in ir.HttpRouteRuleMatchIR, metadata *envoycorev3.Metadata) *envoycorev3.Metadata {
	if in.Parent == nil {
		return metadata
	}

	fields := map[string]*structpb.Value{}
	if in.Parent.Kind != "" {
		fields["kind"] = structpb.NewStringValue(in.Parent.Kind)
	}
	if in.Parent.Group != "" {
		fields["group"] = structpb.NewStringValue(in.Parent.Group)
	}
	if in.Parent.Name != "" {
		fields["name"] = structpb.NewStringValue(in.Parent.Name)
	}
	if in.Parent.Namespace != "" {
		fields["namespace"] = structpb.NewStringValue(in.Parent.Namespace)
	}
	if in.RuleName != "" {
		fields["rule"] = structpb.NewStringValue(in.RuleName)
	} else if in.Name != "" {
		// Generate a unique identifier for the rule in the context if its route that is *not* a valid Gateway API section name.
		// This way, the same field can be used for named and unnamed rules without risk of conflict.
		fields["rule"] = structpb.NewStringValue(fmt.Sprintf("_rule-%d", in.RuleIndex))
	}
	// Gate on unique name being set because default value (0) is a valid index
	if in.Name != "" {
		// Use string value so all fields are strings and because struct number type is floating point.
		fields["match"] = structpb.NewStringValue(fmt.Sprintf("_match-%d", in.MatchIndex))
	}

	if len(fields) == 0 {
		return metadata
	}

	if metadata == nil {
		metadata = &envoycorev3.Metadata{}
	}
	if metadata.FilterMetadata == nil {
		metadata.FilterMetadata = map[string]*structpb.Struct{}
	}
	metadata.FilterMetadata[routeSourceMetadataKey] = &structpb.Struct{Fields: fields}
	return metadata
}

func reportBackendObjectPolicyStatus(
	rp reporter.Reporter,
	ancestorRef gwv1.ParentReference,
	pluginPass TranslationPassPlugins,
	backend *ir.BackendObjectIR,
) {
	if backend == nil {
		return
	}

	gk := wellknown.BackendTLSPolicyGVK.GroupKind()
	policies := backend.AttachedPolicies.Policies[gk]
	if len(policies) == 0 {
		return
	}

	var effectivePolicy *ir.PolicyAtt
	if pass := pluginPass[gk]; pass != nil {
		effectivePolicies, _ := mergePolicies(pass, policies)
		if len(effectivePolicies) > 0 {
			effectivePolicy = &effectivePolicies[0]
		}
	}
	if effectivePolicy == nil {
		effectivePolicy = &policies[0]
	}

	for _, policy := range policies {
		if policy.PolicyRef == nil {
			continue
		}

		key := reporter.PolicyKey{
			Group:     policy.PolicyRef.Group,
			Kind:      policy.PolicyRef.Kind,
			Namespace: policy.PolicyRef.Namespace,
			Name:      policy.PolicyRef.Name,
		}

		ancestorReporter := rp.Policy(key, policy.Generation).AncestorRef(ancestorRef)
		for _, condition := range backendtlspolicyplugin.BuildPolicyConditions(policy, effectivePolicy) {
			ancestorReporter.SetCondition(condition)
		}
	}
}

// reportRouteConfigPolicyErrors reports policy errors to the appropriate reporter based on attachment level.
// we can infer the attachment level of the policy based on a combination of PolicyRef.SectionName and the
// listener's PolicyAncestorRef kind: empty sectionName indicates a gateway-wide policy attachment, non-empty
// sectionName indicates a listener-level policy attachment. For ListenerSet reporting, we cannot rely on the
// sectionName value alone, so we check the ancestor reference kind to make sure we report on that resource
// instead of the Gateway.
//
// Note: this function has different reporting behavior for HTTP vs HTTPS listeners due to how policy attachment
// is handled at higher levels. For HTTPS listeners, this function is called from ComputeRouteConfiguration for
// each attached GK, which can result in condition message overwrites when both Gateway-wide and listener-level
// policies fail. The last SetCondition call wins, which is typically Gateway-wide due to processing order. For HTTP
// listeners, policy errors are handled in runVhostPlugins at the vhost scope and do not call this function,
// avoiding the overwrite issue.
func reportRouteConfigPolicyErrors(r reporter.Reporter, gw ir.GatewayIR, listener ir.ListenerIR, fc ir.FilterChainCommon, policies ...ir.PolicyAtt) {
	for _, policy := range policies {
		if policy.PolicyRef == nil {
			continue
		}
		if len(policy.Errors) == 0 {
			continue
		}
		if policy.PolicyRef.SectionName != "" || *listener.PolicyAncestorRef.Kind == wellknown.XListenerSetKind {
			listenerReporter := getReporterForFilterChain(gw, r, fc)
			listenerReporter.SetCondition(reporter.ListenerCondition{
				Type:    gwv1.ListenerConditionAccepted,
				Status:  metav1.ConditionFalse,
				Reason:  reporter.ListenerReplacedReason,
				Message: policy.FormatErrors(),
			})
			continue
		}
		r.Gateway(gw.SourceObject.Obj).SetCondition(reporter.GatewayCondition{
			Type:    gwv1.GatewayConditionAccepted,
			Status:  metav1.ConditionFalse,
			Reason:  reporter.GatewayReplacedReason,
			Message: policy.FormatErrors(),
		})
	}
}

// reportRejectedSectionPolicies reports status for sectionName-targeted ListenerPolicy attachments
// that were rejected during listener grouping. It runs after all listeners have been translated so
// policies with both valid and rejected targets on the same ancestor report Accepted=True
// (PartiallyValid) alongside their real Attached=True state, while policies with no applied targets
// on that ancestor report Invalid without altering shared reporter precedence rules.
func reportRejectedSectionPolicies(rp reporter.Reporter, gw ir.GatewayIR) {
	if rp == nil {
		return
	}
	type groupKey struct {
		policy   reporter.PolicyKey
		ancestor string
	}
	type aggregated struct {
		key                  reporter.PolicyKey
		ancestorRef          gwv1.ParentReference
		generation           int64
		appliedOnAncestor    bool
		hasNonProtocolReject bool
		messages             []string
	}
	var order []groupKey
	groups := make(map[groupKey]*aggregated)

	for _, l := range gw.Listeners {
		for _, rej := range l.RejectedSectionPolicies {
			if rej.PolicyRef == nil {
				continue
			}
			pk := reporter.PolicyKey{
				Group:     rej.PolicyRef.Group,
				Kind:      rej.PolicyRef.Kind,
				Namespace: rej.PolicyRef.Namespace,
				Name:      rej.PolicyRef.Name,
			}
			var ns string
			if rej.AncestorRef.Namespace != nil {
				ns = string(*rej.AncestorRef.Namespace)
			}
			var grp, kind string
			if rej.AncestorRef.Group != nil {
				grp = string(*rej.AncestorRef.Group)
			}
			if rej.AncestorRef.Kind != nil {
				kind = string(*rej.AncestorRef.Kind)
			}
			gk := groupKey{
				policy:   pk,
				ancestor: fmt.Sprintf("%s/%s/%s/%s", grp, kind, ns, rej.AncestorRef.Name),
			}
			agg, ok := groups[gk]
			if !ok {
				agg = &aggregated{
					key:         pk,
					ancestorRef: rej.AncestorRef,
					generation:  rej.Generation,
				}
				groups[gk] = agg
				order = append(order, gk)
			}
			agg.appliedOnAncestor = agg.appliedOnAncestor || rej.AppliedOnAncestor
			if !rej.ProtocolInapplicable {
				agg.hasNonProtocolReject = true
			}
			if rej.Message != "" && !slices.Contains(agg.messages, rej.Message) {
				agg.messages = append(agg.messages, rej.Message)
			}
		}
	}

	for _, gk := range order {
		agg := groups[gk]
		msg := strings.Join(agg.messages, "; ")
		r := rp.Policy(agg.key, agg.generation).AncestorRef(agg.ancestorRef)
		switch {
		case agg.appliedOnAncestor:
			r.SetCondition(reporter.PolicyCondition{
				Type:               string(shared.PolicyConditionAccepted),
				Status:             metav1.ConditionTrue,
				Reason:             string(shared.PolicyReasonPartiallyValid),
				Message:            msg,
				ObservedGeneration: agg.generation,
			})
		case !agg.hasNonProtocolReject:
			r.SetCondition(reporter.PolicyCondition{
				Type:               string(shared.PolicyConditionAccepted),
				Status:             metav1.ConditionTrue,
				Reason:             string(shared.PolicyReasonValid),
				Message:            reporter.PolicyAcceptedMsg,
				ObservedGeneration: agg.generation,
			})
			r.SetCondition(reporter.PolicyCondition{
				Type:               string(shared.PolicyConditionAttached),
				Status:             metav1.ConditionFalse,
				Reason:             string(shared.PolicyReasonInvalid),
				Message:            msg,
				ObservedGeneration: agg.generation,
			})
		default:
			r.SetCondition(reporter.PolicyCondition{
				Type:               string(shared.PolicyConditionAccepted),
				Status:             metav1.ConditionFalse,
				Reason:             string(shared.PolicyReasonInvalid),
				Message:            msg,
				ObservedGeneration: agg.generation,
			})
		}
	}
}
