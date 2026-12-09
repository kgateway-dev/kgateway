package listener

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	reports "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

// portScopedPolicy is implemented by the IR of a policy that has settings Envoy applies to a whole
// port, whichever listener on the port the policy targets.
type portScopedPolicy interface {
	// PortScopedSettings returns the names of such settings the policy has for a listener on port.
	PortScopedSettings(port uint32) []string
	// WithoutPortScoped returns the policy without such settings.
	WithoutPortScoped() ir.PolicyIR
	// AppliesToHTTPFilterChain and AppliesToTCPFilterChain report whether the policy has any
	// setting that configures an HTTP or a TCP filter chain of a listener on port.
	AppliesToHTTPFilterChain(port uint32) bool
	AppliesToTCPFilterChain(port uint32) bool
}

// portScopedSettingsNotAppliedMsg ends the message of the Accepted condition of a policy that has
// port-scoped settings and targets an HTTPS or TLS listener. It follows the names of the settings
// and of the listeners.
const portScopedSettingsNotAppliedMsg = "Such settings configure a whole port, and a policy that targets an HTTPS or TLS " +
	"listener by sectionName applies to that listener only. Set them in a policy that targets the Gateway, under " +
	"perPort to limit them to one port"

// portScopedReport collects, while the listeners of a Gateway are translated, what each listener
// makes of the ListenerPolicies that target it, to report the port-scoped settings that are not
// applied once per policy. A policy can target several listeners, and the ports of a Gateway are
// translated in no particular order, so a report per listener would replace that of another.
//
// A nil portScopedReport collects nothing.
type portScopedReport struct {
	policies map[string]*portScopedPolicyReport
}

type portScopedPolicyReport struct {
	policy      ir.PolicyAtt
	ancestorRef gwv1.ParentReference
	// notApplied holds, by the name of a listener the policy targets, the port-scoped settings
	// that are not applied to it.
	notApplied map[string][]string
	// applied is set once a listener the policy targets uses any of its settings.
	applied bool
}

// addPortOwner records the valid ListenerPolicies in attached, which target a listener on port
// whose filter chain has the port to itself: an HTTP or a TCP listener. Their port-scoped settings
// are applied. applies reports whether a policy has settings for the listener's filter chain.
func (r *portScopedReport) addPortOwner(
	attached ir.AttachedPolicies,
	ancestorRef gwv1.ParentReference,
	port uint32,
	applies func(portScopedPolicy, uint32) bool,
) {
	for _, pol := range attached.Policies[listenerPolicyGK] {
		report := r.policyReport(pol, ancestorRef)
		if report == nil {
			continue
		}
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		if !ok || len(scoped.PortScopedSettings(port)) > 0 || applies(scoped, port) {
			report.applied = true
		}
	}
}

// addPortSharer records the valid ListenerPolicies in attached, which target listener on port.
// The listener shares the port with others, as HTTPS and TLS listeners do, so their port-scoped
// settings are not applied to it.
// applies reports whether a policy has settings for the listener's filter chain.
func (r *portScopedReport) addPortSharer(
	attached ir.AttachedPolicies,
	ancestorRef gwv1.ParentReference,
	listener string,
	port uint32,
	applies func(portScopedPolicy, uint32) bool,
) {
	for _, pol := range attached.Policies[listenerPolicyGK] {
		report := r.policyReport(pol, ancestorRef)
		if report == nil {
			continue
		}
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		if !ok {
			report.applied = true
			continue
		}
		if names := scoped.PortScopedSettings(port); len(names) > 0 {
			if report.notApplied == nil {
				report.notApplied = map[string][]string{}
			}
			report.notApplied[listener] = names
		}
		if applies(scoped, port) {
			report.applied = true
		}
	}
}

// policyReport returns the report of the policy of pol against ancestorRef. It returns nil when
// pol is not reported on: it has errors, which its status shows instead, or is not a policy object.
func (r *portScopedReport) policyReport(pol ir.PolicyAtt, ancestorRef gwv1.ParentReference) *portScopedPolicyReport {
	if r == nil || pol.PolicyRef == nil || len(pol.Errors) > 0 {
		return nil
	}
	key := pol.PolicyRef.ID() + "/" + string(ptrOrDefault(ancestorRef.Kind)) + "/" +
		string(ptrOrDefault(ancestorRef.Namespace)) + "/" + string(ancestorRef.Name)
	report, ok := r.policies[key]
	if !ok {
		if r.policies == nil {
			r.policies = map[string]*portScopedPolicyReport{}
		}
		report = &portScopedPolicyReport{policy: pol, ancestorRef: ancestorRef}
		r.policies[key] = report
	}
	return report
}

func ptrOrDefault[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// report sets the Accepted condition of the policies that have port-scoped settings that are not
// applied: partially valid when a listener uses other settings of the policy, and invalid when
// nothing of the policy is applied. A policy that also targets the whole of gateway is left out:
// that attachment applies its port-scoped settings.
func (r *portScopedReport) report(reporter reports.Reporter, gateway ir.Gateway) {
	if r == nil {
		return
	}
	gatewayWide := map[string]bool{}
	for _, pol := range gateway.AttachedListenerPolicies.Policies[listenerPolicyGK] {
		if pol.PolicyRef != nil {
			gatewayWide[pol.PolicyRef.ID()] = true
		}
	}
	for _, report := range r.policies {
		ref := report.policy.PolicyRef
		if len(report.notApplied) == 0 || gatewayWide[ref.ID()] {
			continue
		}
		condition := reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             string(shared.PolicyReasonPartiallyValid),
			Message:            notAppliedMessage(report.notApplied),
			ObservedGeneration: report.policy.Generation,
		}
		if !report.applied {
			condition.Status = metav1.ConditionFalse
			condition.Reason = string(shared.PolicyReasonInvalid)
		}
		reporter.Policy(reports.PolicyKey{
			Group:     ref.Group,
			Kind:      ref.Kind,
			Namespace: ref.Namespace,
			Name:      ref.Name,
		}, report.policy.Generation).AncestorRef(report.ancestorRef).SetCondition(condition)
	}
}

// notAppliedMessage names the settings that are not applied and the listeners they are not
// applied to, in an order that does not depend on the order the listeners were translated in.
func notAppliedMessage(notApplied map[string][]string) string {
	listenersBySettings := map[string][]string{}
	for listener, names := range notApplied {
		settings := strings.Join(names, ", ")
		listenersBySettings[settings] = append(listenersBySettings[settings], listener)
	}
	parts := make([]string, 0, len(listenersBySettings))
	for _, settings := range slices.Sorted(maps.Keys(listenersBySettings)) {
		listeners := listenersBySettings[settings]
		slices.Sort(listeners)
		noun := "listener"
		if len(listeners) > 1 {
			noun = "listeners"
		}
		parts = append(parts, fmt.Sprintf("%s on %s %s", settings, noun, strings.Join(listeners, ", ")))
	}
	return "Not applied: " + strings.Join(parts, "; ") + ". " + portScopedSettingsNotAppliedMsg
}

// reportInvalidListenerPolicies reports the ListenerPolicies in attached that have errors as not
// accepted. They stay on the virtual hosts of the HTTP listener they target, which they replace
// with a 500 response, and are reported there; a listener without virtual hosts, such as one
// without routes, would leave them without a status.
func reportInvalidListenerPolicies(reporter reports.Reporter, ancestorRef gwv1.ParentReference, attached ir.AttachedPolicies) {
	for _, pol := range attached.Policies[listenerPolicyGK] {
		if pol.PolicyRef == nil || len(pol.Errors) == 0 {
			continue
		}
		reporter.Policy(reports.PolicyKey{
			Group:     pol.PolicyRef.Group,
			Kind:      pol.PolicyRef.Kind,
			Namespace: pol.PolicyRef.Namespace,
			Name:      pol.PolicyRef.Name,
		}, pol.Generation).AncestorRef(ancestorRef).SetCondition(reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionFalse,
			Reason:             string(shared.PolicyReasonInvalid),
			Message:            pol.FormatErrors(),
			ObservedGeneration: pol.Generation,
		})
	}
}

// portScopedListenerPolicies returns the valid ListenerPolicies in attached that have port-scoped
// settings for a listener on port. They are the policies of a TCP listener that configure the
// Envoy listener; the others only configure its filter chain.
func portScopedListenerPolicies(attached ir.AttachedPolicies, port uint32) ir.AttachedPolicies {
	var pols []ir.PolicyAtt
	for _, pol := range attached.Policies[listenerPolicyGK] {
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		if ok && len(pol.Errors) == 0 && len(scoped.PortScopedSettings(port)) > 0 {
			pols = append(pols, pol)
		}
	}
	if len(pols) == 0 {
		return ir.AttachedPolicies{}
	}
	return ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{listenerPolicyGK: pols}}
}

// withoutPortScopedSettings returns attached as the filter chain of a listener that shares its port
// takes it: without the port-scoped settings of its valid ListenerPolicies, which are not applied
// and so must not win over other policies when the chain's policies are merged. A policy that has
// such settings and nothing for the chain, as applies reports, is left out.
func withoutPortScopedSettings(attached ir.AttachedPolicies, port uint32, applies func(portScopedPolicy, uint32) bool) ir.AttachedPolicies {
	pols := attached.Policies[listenerPolicyGK]
	hasPortScoped := func(pol ir.PolicyAtt) (portScopedPolicy, bool) {
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		return scoped, ok && len(pol.Errors) == 0 && len(scoped.PortScopedSettings(port)) > 0
	}
	if !slices.ContainsFunc(pols, func(pol ir.PolicyAtt) bool { _, ok := hasPortScoped(pol); return ok }) {
		return attached
	}
	chainPols := make([]ir.PolicyAtt, 0, len(pols))
	for _, pol := range pols {
		if scoped, ok := hasPortScoped(pol); ok {
			if !applies(scoped, port) {
				continue
			}
			pol.PolicyIr = scoped.WithoutPortScoped()
		}
		chainPols = append(chainPols, pol)
	}
	// attached is shared with other translations: build a new map.
	out := ir.AttachedPolicies{Policies: maps.Clone(attached.Policies)}
	if len(chainPols) == 0 {
		delete(out.Policies, listenerPolicyGK)
	} else {
		out.Policies[listenerPolicyGK] = chainPols
	}
	return out
}
