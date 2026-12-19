package listener

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/listenerpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	reports "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

// A ListenerPolicy that targets a Gateway applies to all its listeners. One that targets a listener
// by sectionName applies to the Envoy filter chain of that listener, and only to it. Two things
// follow from how Gateway listeners map to Envoy:
//   - Settings that Envoy takes on its listener, which serves a whole port, cannot come from a
//     policy that targets one Gateway listener.
//   - The HTTP listeners on a port share one filter chain, so a policy cannot target one of them.
//
// Both are configured by a policy that targets the Gateway, which can limit them to a port.
//
// This file resolves what each such policy configures, once per listener it targets. The result is
// what the translation of the listener uses, and what the policy's status reports.

var listenerPolicyGK = wellknown.ListenerPolicyGVK.GroupKind()

// sectionScopedPolicy is implemented by the IR of a policy that resolves what it configures on the
// filter chain of a listener it targets by sectionName: see ListenerPolicyIR.ResolveForFilterChain.
type sectionScopedPolicy interface {
	ResolveForFilterChain(protocol gwv1.ProtocolType, port uint32, terminatesTLS bool) listenerpolicy.FilterChainResolution
}

// terminatesTLS reports whether listener terminates TLS, as translateTLSConfig decides it.
func terminatesTLS(listener ir.Listener) bool {
	return listener.TLS != nil && listener.TLS.Mode != nil && *listener.TLS.Mode == gwv1.TLSModeTerminate
}

// resolveSectionListenerPolicies returns listener with each ListenerPolicy that targets it by
// sectionName replaced by what its filter chain applies of it, and without the ones it applies
// nothing of. What each policy makes of the listener is recorded in report. A policy that stays
// attached is one the filter chain applies, so that the translation of the filter chain only
// reports policies it applies. Policies with errors are not resolved: their status reports the
// errors, and they keep replacing what they are attached to.
func resolveSectionListenerPolicies(listener ir.Listener, report *sectionPolicyReport) ir.Listener {
	pols := listener.AttachedPolicies.Policies[listenerPolicyGK]
	if len(pols) == 0 {
		return listener
	}
	port := uint32(listener.Port) //nolint:gosec // G115: Gateway listener port is int32, always positive, safe to convert to uint32
	resolved := make([]ir.PolicyAtt, 0, len(pols))
	changed := false
	for _, pol := range pols {
		scoped, ok := pol.PolicyIr.(sectionScopedPolicy)
		if !ok || pol.PolicyRef == nil || len(pol.Errors) > 0 {
			resolved = append(resolved, pol)
			continue
		}
		resolution := scoped.ResolveForFilterChain(listener.Protocol, port, terminatesTLS(listener))
		report.add(pol, listener, resolution)
		if resolution.Policy == nil {
			changed = true
			continue
		}
		if len(resolution.NotApplied) > 0 {
			changed = true
			pol.PolicyIr = resolution.Policy
		}
		resolved = append(resolved, pol)
	}
	if !changed {
		return listener
	}
	// The attached policies are shared with other translations: build a new map.
	policies := maps.Clone(listener.AttachedPolicies.Policies)
	if len(resolved) == 0 {
		delete(policies, listenerPolicyGK)
	} else {
		policies[listenerPolicyGK] = resolved
	}
	listener.AttachedPolicies = ir.AttachedPolicies{Policies: policies}
	return listener
}

// sectionPolicyReport collects what the listeners of a Gateway make of the policies that target
// them by sectionName, to report each policy once. A policy can target several listeners, and its
// status has one Accepted condition for the Gateway.
type sectionPolicyReport struct {
	policies map[string]*sectionPolicyStatus
}

type sectionPolicyStatus struct {
	policy      ir.PolicyAtt
	ancestorRef gwv1.ParentReference
	// listeners holds, by listener name, the resolution of the policy for the listener.
	listeners map[string]listenerpolicy.FilterChainResolution
}

func (r *sectionPolicyReport) add(pol ir.PolicyAtt, listener ir.Listener, resolution listenerpolicy.FilterChainResolution) {
	ancestorRef := listener.PolicyAncestorRef
	key := pol.PolicyRef.ID() + "/" + string(ptrOrZero(ancestorRef.Kind)) + "/" +
		string(ptrOrZero(ancestorRef.Namespace)) + "/" + string(ancestorRef.Name)
	status, ok := r.policies[key]
	if !ok {
		if r.policies == nil {
			r.policies = map[string]*sectionPolicyStatus{}
		}
		status = &sectionPolicyStatus{
			policy:      pol,
			ancestorRef: ancestorRef,
			listeners:   map[string]listenerpolicy.FilterChainResolution{},
		}
		r.policies[key] = status
	}
	status.listeners[string(listener.Name)] = resolution
}

func ptrOrZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// policyReports returns the Accepted condition of the policies that have settings that are not
// applied: partially valid when a listener applies other settings of the policy, and invalid when
// nothing of the policy is applied. A policy that also targets the whole of gateway is not
// reported: that attachment applies all its settings, to every listener.
//
// The xDS translation reports the policies it applies as accepted. These conditions replace that,
// so they are set once it is done.
func (r *sectionPolicyReport) policyReports(gateway ir.Gateway) []ir.PolicyReport {
	gatewayWide := map[string]bool{}
	for _, pol := range gateway.AttachedListenerPolicies.Policies[listenerPolicyGK] {
		if pol.PolicyRef != nil {
			gatewayWide[pol.PolicyRef.ID()] = true
		}
	}
	var out []ir.PolicyReport
	for _, key := range slices.Sorted(maps.Keys(r.policies)) {
		status := r.policies[key]
		ref := status.policy.PolicyRef
		if gatewayWide[ref.ID()] || status.complete() {
			continue
		}
		condition := reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             string(shared.PolicyReasonPartiallyValid),
			Message:            status.message(),
			ObservedGeneration: status.policy.Generation,
		}
		if !status.applied() {
			condition.Status = metav1.ConditionFalse
			condition.Reason = string(shared.PolicyReasonInvalid)
		}
		out = append(out, ir.PolicyReport{
			Policy: reports.PolicyKey{
				Group:     ref.Group,
				Kind:      ref.Kind,
				Namespace: ref.Namespace,
				Name:      ref.Name,
			},
			Generation:  status.policy.Generation,
			AncestorRef: status.ancestorRef,
			Condition:   condition,
		})
	}
	return out
}

// applied reports whether a listener applies settings of the policy.
func (s *sectionPolicyStatus) applied() bool {
	for _, res := range s.listeners {
		if res.Policy != nil {
			return true
		}
	}
	return false
}

// complete reports whether every listener applies every setting of the policy.
func (s *sectionPolicyStatus) complete() bool {
	for _, res := range s.listeners {
		if res.Policy == nil || len(res.NotApplied) > 0 {
			return false
		}
	}
	return true
}

// message names the settings that are not applied and the listeners they are not applied to, in an
// order that does not depend on the order of the listeners. It then says where to set the ones
// that a policy targeting the Gateway can apply.
func (s *sectionPolicyStatus) message() string {
	listenersBySettings := map[string][]string{}
	var shared, noSettings, portWide []string
	for _, listener := range slices.Sorted(maps.Keys(s.listeners)) {
		res := s.listeners[listener]
		switch {
		case res.SharedFilterChain:
			shared = append(shared, listener)
		case len(res.NotApplied) > 0:
			settings := strings.Join(res.NotApplied, ", ")
			listenersBySettings[settings] = append(listenersBySettings[settings], listener)
		case res.Policy == nil:
			noSettings = append(noSettings, listener)
		}
		for _, name := range res.PortWide {
			if !slices.Contains(portWide, name) {
				portWide = append(portWide, name)
			}
		}
	}
	var parts []string
	for _, settings := range slices.Sorted(maps.Keys(listenersBySettings)) {
		parts = append(parts, fmt.Sprintf("%s on %s", settings, listenerNames("listener", listenersBySettings[settings])))
	}
	if len(shared) > 0 {
		parts = append(parts, "all settings on "+listenerNames("HTTP listener", shared))
	}
	var message string
	if len(parts) > 0 {
		message = "Not applied: " + strings.Join(parts, "; ") + "."
	}
	if len(noSettings) > 0 {
		message += fmt.Sprintf(" The policy has no settings for the port of %s.", listenerNames("listener", noSettings))
	}
	if len(portWide) > 0 {
		verb, pronoun := "configures", "it"
		if len(portWide) > 1 {
			verb, pronoun = "configure", "them"
		}
		message += fmt.Sprintf(" %s %s a whole port: set %s in a policy that targets the Gateway, under default or perPort.",
			strings.Join(portWide, ", "), verb, pronoun)
	}
	if len(shared) > 0 {
		message += " The HTTP listeners on a port share one filter chain: set their settings in a policy that targets the Gateway."
	}
	return strings.TrimPrefix(message, " ")
}

func listenerNames(noun string, names []string) string {
	names = slices.Sorted(slices.Values(names))
	if len(names) > 1 {
		noun += "s"
	}
	return noun + " " + strings.Join(names, ", ")
}

// reportInvalidListenerPolicies reports the ListenerPolicies that target listener by sectionName
// and have errors as not accepted. The translation of what they are attached to reports them too,
// but not every listener gets that far: one without routes has no virtual host or TCP filter chain.
func reportInvalidListenerPolicies(reporter reports.Reporter, listener ir.Listener) {
	for _, pol := range listener.AttachedPolicies.Policies[listenerPolicyGK] {
		if pol.PolicyRef == nil || len(pol.Errors) == 0 {
			continue
		}
		reporter.Policy(reports.PolicyKey{
			Group:     pol.PolicyRef.Group,
			Kind:      pol.PolicyRef.Kind,
			Namespace: pol.PolicyRef.Namespace,
			Name:      pol.PolicyRef.Name,
		}, pol.Generation).AncestorRef(listener.PolicyAncestorRef).SetCondition(reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionFalse,
			Reason:             string(shared.PolicyReasonInvalid),
			Message:            pol.FormatErrors(),
			ObservedGeneration: pol.Generation,
		})
	}
}
