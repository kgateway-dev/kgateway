package listener

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/listenerpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	sdkreporter "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// stubPolicyIR is a policy with the given port-scoped settings, and settings for the filter chains
// of the listed protocols. With terminatedOnly, it only has them for a listener that terminates TLS.
type stubPolicyIR struct {
	portScoped     []string
	filterChain    []gwv1.ProtocolType
	terminatedOnly bool
}

func (s stubPolicyIR) CreationTime() time.Time { return time.Time{} }

func (s stubPolicyIR) Equals(in any) bool {
	other, ok := in.(stubPolicyIR)
	return ok && slices.Equal(s.portScoped, other.portScoped) && slices.Equal(s.filterChain, other.filterChain) &&
		s.terminatedOnly == other.terminatedOnly
}

func (s stubPolicyIR) ResolveForFilterChain(protocol gwv1.ProtocolType, _ uint32, terminatesTLS bool) listenerpolicy.FilterChainResolution {
	if protocol == gwv1.HTTPProtocolType {
		return listenerpolicy.FilterChainResolution{SharedHTTP: true}
	}
	result := listenerpolicy.FilterChainResolution{PortScoped: s.portScoped, NotApplied: slices.Clone(s.portScoped)}
	if slices.Contains(s.filterChain, protocol) && (terminatesTLS || !s.terminatedOnly) {
		s.portScoped = nil
		result.Policy = s
	} else {
		for _, p := range s.filterChain {
			result.NotApplied = append(result.NotApplied, strings.ToLower(string(p))+"Settings")
		}
	}
	return result
}

var testAncestor = gwv1.ParentReference{
	Kind:      new(gwv1.Kind("Gateway")),
	Namespace: new(gwv1.Namespace("default")),
	Name:      "gw",
}

func listenerPolicyAtt(name string, policy ir.PolicyIR, errs ...error) ir.PolicyAtt {
	return ir.PolicyAtt{
		GroupKind: listenerPolicyGK,
		PolicyIr:  policy,
		PolicyRef: &ir.AttachedPolicyRef{
			Group:     listenerPolicyGK.Group,
			Kind:      listenerPolicyGK.Kind,
			Namespace: "default",
			Name:      name,
		},
		Errors: errs,
	}
}

func testListener(name string, protocol gwv1.ProtocolType, pols ...ir.PolicyAtt) ir.Listener {
	var tls *gwv1.ListenerTLSConfig
	if protocol == gwv1.HTTPSProtocolType || protocol == gwv1.TLSProtocolType {
		tls = &gwv1.ListenerTLSConfig{Mode: new(gwv1.TLSModeTerminate)}
	}
	return ir.Listener{
		Listener:          gwv1.Listener{Name: gwv1.SectionName(name), Protocol: protocol, Port: 8443, TLS: tls},
		PolicyAncestorRef: testAncestor,
		AttachedPolicies:  ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{listenerPolicyGK: pols}},
	}
}

func policyNames(listener ir.Listener) []string {
	pols := listener.AttachedPolicies.Policies[listenerPolicyGK]
	names := make([]string, 0, len(pols))
	for _, pol := range pols {
		names = append(names, pol.PolicyRef.Name)
	}
	return names
}

func acceptedCondition(t *testing.T, rm reports.ReportMap, name string) *metav1.Condition {
	t.Helper()
	pr := rm.PolicyReport(sdkreporter.PolicyKey{Group: listenerPolicyGK.Group, Kind: listenerPolicyGK.Kind, Namespace: "default", Name: name})
	if pr == nil {
		return nil
	}
	report, ok := pr.AncestorRef(testAncestor).(*reports.AncestorRefReport)
	require.True(t, ok)
	return meta.FindStatusCondition(report.Conditions, string(shared.PolicyConditionAccepted))
}

var (
	https       = []gwv1.ProtocolType{gwv1.HTTPSProtocolType}
	chainOnly   = stubPolicyIR{filterChain: https}
	portOnly    = stubPolicyIR{portScoped: []string{"proxyProtocol", "tcpKeepalive"}}
	portAndHTTP = stubPolicyIR{portScoped: []string{"proxyProtocol"}, filterChain: https}
)

func TestResolveSectionListenerPolicies(t *testing.T) {
	t.Run("an HTTPS listener takes the settings for its filter chain", func(t *testing.T) {
		withoutRef := ir.PolicyAtt{GroupKind: listenerPolicyGK, PolicyIr: portOnly}
		in := testListener("https", gwv1.HTTPSProtocolType,
			listenerPolicyAtt("chain-only", chainOnly),
			listenerPolicyAtt("port-and-chain", portAndHTTP),
			listenerPolicyAtt("port-only", portOnly),
			listenerPolicyAtt("invalid", portOnly, errors.New("broken")),
			listenerPolicyAtt("tcp-settings", stubPolicyIR{portScoped: []string{"proxyProtocol"}, filterChain: []gwv1.ProtocolType{gwv1.TCPProtocolType}}),
			listenerPolicyAtt("tcp-settings-only", stubPolicyIR{filterChain: []gwv1.ProtocolType{gwv1.TCPProtocolType}}),
		)
		in.AttachedPolicies.Policies[listenerPolicyGK] = append(in.AttachedPolicies.Policies[listenerPolicyGK], withoutRef)
		trafficPolicyGK := schema.GroupKind{Group: "gateway.kgateway.dev", Kind: "TrafficPolicy"}
		in.AttachedPolicies.Policies[trafficPolicyGK] = []ir.PolicyAtt{{GroupKind: trafficPolicyGK}}

		var report sectionPolicyReport
		got := resolveSectionListenerPolicies(in, &report)

		pols := got.AttachedPolicies.Policies[listenerPolicyGK]
		require.Len(t, pols, 4, "the policies with nothing for an HTTPS filter chain are left out")
		assert.Equal(t, chainOnly, pols[0].PolicyIr)
		assert.Equal(t, sectionPolicyPriority, pols[0].HierarchicalPriority)
		assert.Equal(t, sectionPolicyPriority, pols[2].HierarchicalPriority, "an invalid section must not share the Gateway priority")
		assert.Zero(t, in.AttachedPolicies.Policies[listenerPolicyGK][3].HierarchicalPriority)
		assert.Equal(t, stubPolicyIR{filterChain: https}, pols[1].PolicyIr, "the port-scoped settings are removed")
		assert.Equal(t, "invalid", pols[2].PolicyRef.Name, "a policy with errors is not resolved")
		assert.Equal(t, portOnly, pols[2].PolicyIr)
		assert.Nil(t, pols[3].PolicyRef, "an attachment that is not a policy object is not resolved")
		assert.Len(t, got.AttachedPolicies.Policies[trafficPolicyGK], 1, "other policies stay")

		assert.Len(t, in.AttachedPolicies.Policies[listenerPolicyGK], 7, "the input is not changed")
		assert.Equal(t, portAndHTTP, in.AttachedPolicies.Policies[listenerPolicyGK][1].PolicyIr)
	})

	t.Run("a listener whose policies are all applied is returned as is", func(t *testing.T) {
		in := testListener("https", gwv1.HTTPSProtocolType, listenerPolicyAtt("chain-only", chainOnly))
		var report sectionPolicyReport
		got := resolveSectionListenerPolicies(in, &report)
		assert.Equal(t, []string{"chain-only"}, policyNames(got))
		rm := reports.NewReportMap()
		for _, c := range report.conditions(ir.Gateway{}) {
			c.Report(reports.NewReporter(&rm))
		}
		assert.Nil(t, acceptedCondition(t, rm, "chain-only"), "ordinary acceptance belongs to the chain")
	})

	t.Run("a listener that does not terminate TLS takes no setting that needs it to", func(t *testing.T) {
		needsTermination := stubPolicyIR{portScoped: []string{"proxyProtocol"}, filterChain: []gwv1.ProtocolType{gwv1.TLSProtocolType}, terminatedOnly: true}
		terminating := testListener("tls", gwv1.TLSProtocolType, listenerPolicyAtt("mtls", needsTermination))
		passthrough := testListener("tls", gwv1.TLSProtocolType, listenerPolicyAtt("mtls", needsTermination))
		passthrough.TLS = &gwv1.ListenerTLSConfig{Mode: new(gwv1.TLSModePassthrough)}

		var report sectionPolicyReport
		assert.Equal(t, []string{"mtls"}, policyNames(resolveSectionListenerPolicies(terminating, &report)))
		assert.Empty(t, policyNames(resolveSectionListenerPolicies(passthrough, &report)))
	})

	t.Run("an HTTP listener takes no policy, except those with errors", func(t *testing.T) {
		in := testListener("http", gwv1.HTTPProtocolType,
			listenerPolicyAtt("chain-only", chainOnly),
			listenerPolicyAtt("invalid", chainOnly, errors.New("broken")),
		)
		var report sectionPolicyReport
		got := resolveSectionListenerPolicies(in, &report)
		assert.Equal(t, []string{"invalid"}, policyNames(got), "a policy with errors keeps replacing the listener's virtual hosts")

		got = resolveSectionListenerPolicies(testListener("http", gwv1.HTTPProtocolType, listenerPolicyAtt("chain-only", chainOnly)), &report)
		_, ok := got.AttachedPolicies.Policies[listenerPolicyGK]
		assert.False(t, ok, "no ListenerPolicy is left")
	})
}

func TestSectionPolicyReport(t *testing.T) {
	report := func(t *testing.T, gateway ir.Gateway, listeners ...ir.Listener) reports.ReportMap {
		t.Helper()
		var collected sectionPolicyReport
		for _, listener := range listeners {
			resolveSectionListenerPolicies(listener, &collected)
		}
		rm := reports.NewReportMap()
		for _, c := range collected.conditions(gateway) {
			c.Report(reports.NewReporter(&rm))
		}
		return rm
	}

	t.Run("names the settings and the listeners once, whatever order the listeners come in", func(t *testing.T) {
		listeners := []ir.Listener{
			testListener("https-b", gwv1.HTTPSProtocolType, listenerPolicyAtt("multi", portAndHTTP)),
			testListener("https-a", gwv1.HTTPSProtocolType, listenerPolicyAtt("multi", portAndHTTP)),
			testListener("https-c", gwv1.HTTPSProtocolType, listenerPolicyAtt("multi", stubPolicyIR{portScoped: []string{"tcpKeepalive"}, filterChain: https})),
			testListener("http-b", gwv1.HTTPProtocolType, listenerPolicyAtt("multi", portAndHTTP)),
			testListener("http-a", gwv1.HTTPProtocolType, listenerPolicyAtt("multi", portAndHTTP)),
		}
		var messages []string
		for range 2 {
			cond := acceptedCondition(t, report(t, ir.Gateway{}, listeners...), "multi")
			require.NotNil(t, cond)
			assert.Equal(t, metav1.ConditionTrue, cond.Status)
			assert.Equal(t, string(shared.PolicyReasonPartiallyValid), cond.Reason)
			messages = append(messages, cond.Message)
			slices.Reverse(listeners)
		}
		assert.Equal(t, messages[0], messages[1])
		assert.Equal(t, "Not applied: proxyProtocol on listeners https-a, https-b; tcpKeepalive on listener https-c; "+
			"all settings on HTTP listeners http-a, http-b. "+
			"proxyProtocol, tcpKeepalive configure a whole port: set them in a policy that targets the Gateway, under default or perPort. "+
			"The HTTP listeners on a port share one filter chain: set their settings in a policy that targets the Gateway.", messages[0])
	})

	t.Run("a policy of which nothing is applied is invalid", func(t *testing.T) {
		rm := report(t, ir.Gateway{},
			testListener("https", gwv1.HTTPSProtocolType, listenerPolicyAtt("port-only", portOnly), listenerPolicyAtt("invalid", portOnly, errors.New("broken"))),
			testListener("http", gwv1.HTTPProtocolType, listenerPolicyAtt("http-only", chainOnly)),
		)
		for _, name := range []string{"port-only", "http-only"} {
			cond := acceptedCondition(t, rm, name)
			require.NotNil(t, cond, "policy %s must be reported", name)
			assert.Equal(t, metav1.ConditionFalse, cond.Status)
			assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
		}
		assert.Nil(t, acceptedCondition(t, rm, "invalid"), "a policy with errors is reported with its errors, elsewhere")
	})

	t.Run("a policy that no listener it targets can use is invalid, whatever the reason", func(t *testing.T) {
		tcpOnly := stubPolicyIR{filterChain: []gwv1.ProtocolType{gwv1.TCPProtocolType}}
		rm := report(t, ir.Gateway{},
			testListener("http", gwv1.HTTPProtocolType, listenerPolicyAtt("nowhere", tcpOnly)),
			testListener("https-b", gwv1.HTTPSProtocolType, listenerPolicyAtt("nowhere", tcpOnly), listenerPolicyAtt("unused", tcpOnly)),
			testListener("https-a", gwv1.HTTPSProtocolType, listenerPolicyAtt("unused", tcpOnly)),
		)
		cond := acceptedCondition(t, rm, "nowhere")
		require.NotNil(t, cond)
		assert.Equal(t, metav1.ConditionFalse, cond.Status)
		assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
		assert.Contains(t, cond.Message, "Not applied: tcpSettings on listener https-b; all settings on HTTP listener http. ")

		cond = acceptedCondition(t, rm, "unused")
		require.NotNil(t, cond)
		assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
		assert.Equal(t, "Not applied: tcpSettings on listeners https-a, https-b.", cond.Message,
			"nothing here can be set in a policy that targets the Gateway instead, so the message does not say so")
	})

	t.Run("names every setting of a listener that takes none of them, and advises on the port-scoped ones only", func(t *testing.T) {
		passthrough := func(name string, pol stubPolicyIR) ir.Listener {
			l := testListener(name, gwv1.TLSProtocolType, listenerPolicyAtt("mtls-and-port", pol))
			l.TLS = &gwv1.ListenerTLSConfig{Mode: new(gwv1.TLSModePassthrough)}
			return l
		}
		mtlsAndPort := stubPolicyIR{portScoped: []string{"proxyProtocol"}, filterChain: []gwv1.ProtocolType{gwv1.TLSProtocolType}, terminatedOnly: true}
		rm := report(t, ir.Gateway{}, passthrough("tls-b", mtlsAndPort), passthrough("tls-a", mtlsAndPort))
		cond := acceptedCondition(t, rm, "mtls-and-port")
		require.NotNil(t, cond)
		assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
		assert.Equal(t, "Not applied: proxyProtocol, tlsSettings on listeners tls-a, tls-b. "+
			"proxyProtocol configures a whole port: set it in a policy that targets the Gateway, under default or perPort.", cond.Message)

		cond = acceptedCondition(t, report(t, ir.Gateway{}, passthrough("tls", stubPolicyIR{})), "mtls-and-port")
		require.NotNil(t, cond)
		assert.Equal(t, "The policy has no settings for the port of listener tls.", cond.Message)
	})

	t.Run("a policy applied to another listener is partially valid", func(t *testing.T) {
		rm := report(t, ir.Gateway{},
			testListener("http", gwv1.HTTPProtocolType, listenerPolicyAtt("both", chainOnly)),
			testListener("https", gwv1.HTTPSProtocolType, listenerPolicyAtt("both", chainOnly)),
		)
		cond := acceptedCondition(t, rm, "both")
		require.NotNil(t, cond)
		assert.Equal(t, string(shared.PolicyReasonPartiallyValid), cond.Reason)
		assert.Contains(t, cond.Message, "Not applied: all settings on HTTP listener http. ")
	})

	t.Run("a policy that also targets the whole Gateway is not reported", func(t *testing.T) {
		att := listenerPolicyAtt("gateway-wide-too", portOnly)
		gateway := ir.Gateway{AttachedListenerPolicies: ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{listenerPolicyGK: {att}}}}
		rm := report(t, gateway, testListener("https", gwv1.HTTPSProtocolType, att))
		assert.Nil(t, acceptedCondition(t, rm, "gateway-wide-too"), "the Gateway-wide attachment applies all its settings")
	})
}

func TestReportInvalidListenerPolicies(t *testing.T) {
	rm := reports.NewReportMap()
	reportInvalidListenerPolicies(reports.NewReporter(&rm), testListener("http", gwv1.HTTPProtocolType,
		listenerPolicyAtt("valid", chainOnly),
		listenerPolicyAtt("invalid", chainOnly, errors.New("broken")),
	))
	assert.Nil(t, acceptedCondition(t, rm, "valid"), "a valid policy is reported where it is applied")
	cond := acceptedCondition(t, rm, "invalid")
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
	assert.Equal(t, "broken", cond.Message)
}
