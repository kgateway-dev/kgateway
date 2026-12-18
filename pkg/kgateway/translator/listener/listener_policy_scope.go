package listener

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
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

// sectionScopedPolicy is implemented by the IR of a policy that has settings a filter chain cannot
// take.
type sectionScopedPolicy interface {
	// PortScopedSettings returns the names of the settings the policy has, for a listener on port,
	// that configure a whole port.
	PortScopedSettings(port uint32) []string
	// WithoutPortScoped returns the policy without those settings.
	WithoutPortScoped() ir.PolicyIR
	// AppliesToFilterChain reports whether the policy has, for a listener of protocol on port, any
	// setting that configures the listener's filter chain. terminatesTLS says whether the listener
	// terminates TLS.
	AppliesToFilterChain(protocol gwv1.ProtocolType, terminatesTLS bool, port uint32) bool
	// FilterChainSettings returns the names of the other settings the policy has, for a listener
	// on port, whatever filter chain they are for.
	FilterChainSettings(port uint32) []string
}

// terminatesTLS reports whether listener terminates TLS, as translateTLSConfig decides it.
func terminatesTLS(listener ir.Listener) bool {
	return listener.TLS != nil && listener.TLS.Mode != nil && *listener.TLS.Mode == gwv1.TLSModeTerminate
}

// resolveSectionListenerPolicies returns listener with the ListenerPolicies that target it by
// sectionName reduced to what its filter chain takes: without their port-scoped settings, and
// without the policies that have nothing for the filter chain. What is left out is recorded in
// report. A policy that stays attached is one the filter chain applies, so that the translation of
// the filter chain only reports policies it applies. Policies with errors are not resolved: their
// status reports the errors, and they keep replacing what they are attached to.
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
		if listener.Protocol == gwv1.HTTPProtocolType {
			report.add(pol, listener, sectionPolicyResult{sharedFilterChain: true})
			changed = true
			continue
		}
		portScoped := scoped.PortScopedSettings(port)
		applies := scoped.AppliesToFilterChain(listener.Protocol, terminatesTLS(listener), port)
		notApplied := portScoped
		if !applies {
			// The filter chain takes none of the other settings either.
			notApplied = slices.Concat(portScoped, scoped.FilterChainSettings(port))
		}
		report.add(pol, listener, sectionPolicyResult{
			notApplied: notApplied,
			portScoped: portScoped,
			applied:    applies,
			noSettings: !applies && len(notApplied) == 0,
		})
		switch {
		case !applies:
			changed = true
		case len(portScoped) > 0:
			changed = true
			pol.PolicyIr = scoped.WithoutPortScoped()
			resolved = append(resolved, pol)
		default:
			resolved = append(resolved, pol)
		}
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

// sectionPolicyResult is what one listener makes of a policy that targets it by sectionName.
type sectionPolicyResult struct {
	// notApplied names the settings of the policy that are not applied to the listener.
	notApplied []string
	// portScoped names those of them that configure a whole port.
	portScoped []string
	// sharedFilterChain is set for an HTTP listener: nothing of the policy is applied.
	sharedFilterChain bool
	// applied is set when the listener's filter chain takes settings of the policy.
	applied bool
	// noSettings is set when the policy has no setting for the listener's port.
	noSettings bool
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
	// notApplied holds, by listener name, the settings that are not applied to the listener.
	notApplied map[string][]string
	// portScoped holds, by listener name, the port-scoped settings that are not applied.
	portScoped map[string][]string
	// noSettings holds the names of the listeners for whose port the policy has no setting.
	noSettings []string
	// sharedFilterChain holds the names of the HTTP listeners the policy targets.
	sharedFilterChain []string
	// applied is set once a listener's filter chain takes settings of the policy.
	applied bool
}

func (r *sectionPolicyReport) add(pol ir.PolicyAtt, listener ir.Listener, result sectionPolicyResult) {
	ancestorRef := listener.PolicyAncestorRef
	key := pol.PolicyRef.ID() + "/" + string(ptrOrZero(ancestorRef.Kind)) + "/" +
		string(ptrOrZero(ancestorRef.Namespace)) + "/" + string(ancestorRef.Name)
	status, ok := r.policies[key]
	if !ok {
		if r.policies == nil {
			r.policies = map[string]*sectionPolicyStatus{}
		}
		status = &sectionPolicyStatus{policy: pol, ancestorRef: ancestorRef}
		r.policies[key] = status
	}
	name := string(listener.Name)
	if len(result.notApplied) > 0 {
		if status.notApplied == nil {
			status.notApplied = map[string][]string{}
		}
		status.notApplied[name] = result.notApplied
	}
	if len(result.portScoped) > 0 {
		if status.portScoped == nil {
			status.portScoped = map[string][]string{}
		}
		status.portScoped[name] = result.portScoped
	}
	if result.noSettings {
		status.noSettings = append(status.noSettings, name)
	}
	if result.sharedFilterChain {
		status.sharedFilterChain = append(status.sharedFilterChain, name)
	}
	status.applied = status.applied || result.applied
}

func ptrOrZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// report sets the Accepted condition of the policies that have settings that are not applied:
// partially valid when a listener takes other settings of the policy, and invalid when nothing of
// the policy is applied. A policy that also targets the whole of gateway is not reported: that
// attachment applies all its settings, to every listener.
func (r *sectionPolicyReport) report(reporter reports.Reporter, gateway ir.Gateway) {
	gatewayWide := map[string]bool{}
	for _, pol := range gateway.AttachedListenerPolicies.Policies[listenerPolicyGK] {
		if pol.PolicyRef != nil {
			gatewayWide[pol.PolicyRef.ID()] = true
		}
	}
	for _, status := range r.policies {
		ref := status.policy.PolicyRef
		if len(status.notApplied) == 0 && len(status.noSettings) == 0 && len(status.sharedFilterChain) == 0 || gatewayWide[ref.ID()] {
			continue
		}
		condition := reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             string(shared.PolicyReasonPartiallyValid),
			Message:            status.message(),
			ObservedGeneration: status.policy.Generation,
		}
		if !status.applied {
			condition.Status = metav1.ConditionFalse
			condition.Reason = string(shared.PolicyReasonInvalid)
		}
		reporter.Policy(reports.PolicyKey{
			Group:     ref.Group,
			Kind:      ref.Kind,
			Namespace: ref.Namespace,
			Name:      ref.Name,
		}, status.policy.Generation).AncestorRef(status.ancestorRef).SetCondition(condition)
	}
}

// message names the settings that are not applied and the listeners they are not applied to, in an
// order that does not depend on the order of the listeners. It then says where to set the ones
// that a policy targeting the Gateway can apply.
func (s *sectionPolicyStatus) message() string {
	listenersBySettings := map[string][]string{}
	for listener, names := range s.notApplied {
		settings := strings.Join(names, ", ")
		listenersBySettings[settings] = append(listenersBySettings[settings], listener)
	}
	var parts []string
	for _, settings := range slices.Sorted(maps.Keys(listenersBySettings)) {
		parts = append(parts, fmt.Sprintf("%s on %s", settings, listenerNames("listener", listenersBySettings[settings])))
	}
	if len(s.sharedFilterChain) > 0 {
		parts = append(parts, "all settings on "+listenerNames("HTTP listener", s.sharedFilterChain))
	}
	var message string
	if len(parts) > 0 {
		message = "Not applied: " + strings.Join(parts, "; ") + "."
	}
	if len(s.noSettings) > 0 {
		message += fmt.Sprintf(" The policy has no settings for the port of %s.", listenerNames("listener", s.noSettings))
	}
	if names := s.portScopedNames(); len(names) > 0 {
		verb, pronoun := "configures", "it"
		if len(names) > 1 {
			verb, pronoun = "configure", "them"
		}
		message += fmt.Sprintf(" %s %s a whole port: set %s in a policy that targets the Gateway, under default or perPort.",
			strings.Join(names, ", "), verb, pronoun)
	}
	if len(s.sharedFilterChain) > 0 {
		message += " The HTTP listeners on a port share one filter chain: set their settings in a policy that targets the Gateway."
	}
	return strings.TrimPrefix(message, " ")
}

// portScopedNames returns the names of the port-scoped settings that are not applied, each once,
// in the order the listeners name them, taking the listeners by name.
func (s *sectionPolicyStatus) portScopedNames() []string {
	var names []string
	for _, listener := range slices.Sorted(maps.Keys(s.portScoped)) {
		for _, name := range s.portScoped[listener] {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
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
