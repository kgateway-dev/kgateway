package listener

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	sdkreporter "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// stubPolicyIR is a policy with the given port-scoped settings, and settings for an HTTP or a TCP
// filter chain if http or tcp is set.
type stubPolicyIR struct {
	ct         time.Time
	portScoped []string
	http, tcp  bool
}

func (s stubPolicyIR) CreationTime() time.Time { return s.ct }

func (s stubPolicyIR) Equals(in any) bool {
	other, ok := in.(stubPolicyIR)
	return ok && s.ct.Equal(other.ct) && slices.Equal(s.portScoped, other.portScoped) && s.http == other.http && s.tcp == other.tcp
}

func (s stubPolicyIR) PortScopedSettings(uint32) []string { return s.portScoped }

func (s stubPolicyIR) WithoutPortScoped() ir.PolicyIR {
	s.portScoped = nil
	return s
}

func (s stubPolicyIR) AppliesToHTTPFilterChain(uint32) bool { return s.http }

func (s stubPolicyIR) AppliesToTCPFilterChain(uint32) bool { return s.tcp }

func listenerPolicyAtt(name, section string, policy stubPolicyIR, errs ...error) ir.PolicyAtt {
	return ir.PolicyAtt{
		GroupKind: listenerPolicyGK,
		PolicyIr:  policy,
		PolicyRef: &ir.AttachedPolicyRef{
			Group:       listenerPolicyGK.Group,
			Kind:        listenerPolicyGK.Kind,
			Namespace:   "default",
			Name:        name,
			SectionName: section,
		},
		Errors: errs,
	}
}

func createdAt(seconds int64) stubPolicyIR {
	return stubPolicyIR{ct: time.Unix(seconds, 0), http: true}
}

func attachedListenerPolicies(pols ...ir.PolicyAtt) ir.AttachedPolicies {
	return ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{listenerPolicyGK: pols}}
}

func policyNames(attached ir.AttachedPolicies) []string {
	pols := attached.Policies[listenerPolicyGK]
	names := make([]string, 0, len(pols))
	for _, pol := range pols {
		if pol.PolicyRef == nil {
			names = append(names, "")
			continue
		}
		names = append(names, pol.PolicyRef.Name)
	}
	return names
}

func TestHTTPFilterChainListenerPolicies(t *testing.T) {
	listenerA := httpFilterChainParent{attachedPolicies: attachedListenerPolicies(
		listenerPolicyAtt("newer", "a", createdAt(200)),
		listenerPolicyAtt("both", "a", createdAt(300)),
		listenerPolicyAtt("invalid", "a", createdAt(50), errors.New("broken")),
	)}
	listenerB := httpFilterChainParent{attachedPolicies: attachedListenerPolicies(
		listenerPolicyAtt("older", "b", createdAt(100)),
		listenerPolicyAtt("both", "b", createdAt(300)),
	)}

	want := []string{"older", "newer", "both"}
	chain := &httpFilterChain{parents: []httpFilterChainParent{listenerA, listenerB}}
	assert.Equal(t, want, policyNames(chain.listenerPolicies()),
		"valid policies are ordered oldest first, and a policy that targets both listeners is listed once")
	chain = &httpFilterChain{parents: []httpFilterChainParent{listenerB, listenerA}}
	assert.Equal(t, want, policyNames(chain.listenerPolicies()),
		"the order of the listeners does not change the order of the policies")

	withoutRef := ir.PolicyAtt{GroupKind: listenerPolicyGK, PolicyIr: createdAt(10)}
	chain = &httpFilterChain{parents: []httpFilterChainParent{
		{attachedPolicies: attachedListenerPolicies(withoutRef)},
		{attachedPolicies: attachedListenerPolicies(withoutRef)},
	}}
	assert.Len(t, chain.listenerPolicies().Policies[listenerPolicyGK], 2,
		"attachments that are not policy objects are all kept")
}

func TestWithoutValidListenerPolicies(t *testing.T) {
	trafficPolicyGK := schema.GroupKind{Group: "gateway.kgateway.dev", Kind: "TrafficPolicy"}
	attached := attachedListenerPolicies(
		listenerPolicyAtt("valid", "a", createdAt(100)),
		listenerPolicyAtt("invalid", "a", createdAt(200), errors.New("broken")),
	)
	attached.Policies[trafficPolicyGK] = []ir.PolicyAtt{{GroupKind: trafficPolicyGK, PolicyIr: createdAt(100)}}

	got := withoutValidListenerPolicies(attached)
	assert.Equal(t, []string{"invalid"}, policyNames(got),
		"a ListenerPolicy with errors stays, to replace the listener's virtual hosts")
	assert.Len(t, got.Policies[trafficPolicyGK], 1, "other policies stay")
	assert.Len(t, attached.Policies[listenerPolicyGK], 2, "the input is not changed")
}

func TestPortScopedSettingsOfListenerPolicies(t *testing.T) {
	const port = uint32(8443)
	portOnly := stubPolicyIR{portScoped: []string{"proxyProtocol", "tcpKeepalive"}}
	portAndChain := stubPolicyIR{portScoped: []string{"proxyProtocol"}, http: true}
	portAndTCP := stubPolicyIR{portScoped: []string{"tcpKeepalive"}, tcp: true}
	attached := attachedListenerPolicies(
		listenerPolicyAtt("chain-only", "a", createdAt(100)),
		listenerPolicyAtt("port-and-chain", "a", portAndChain),
		listenerPolicyAtt("port-and-tcp", "a", portAndTCP),
		listenerPolicyAtt("port-only", "a", portOnly),
		listenerPolicyAtt("invalid-port-only", "a", portOnly, errors.New("broken")),
	)

	t.Run("the filter chain takes the policies without their port-scoped settings", func(t *testing.T) {
		got := withoutPortScopedSettings(attached, port, portScopedPolicy.AppliesToHTTPFilterChain)
		assert.Equal(t, []string{"chain-only", "port-and-chain", "invalid-port-only"}, policyNames(got),
			"policies with nothing for an HTTP filter chain are left out; one with errors stays, to replace the listener")
		for _, pol := range got.Policies[listenerPolicyGK] {
			if len(pol.Errors) > 0 {
				continue
			}
			scoped, ok := pol.PolicyIr.(portScopedPolicy)
			require.True(t, ok)
			assert.Empty(t, scoped.PortScopedSettings(port), "policy %s keeps no port-scoped setting", pol.PolicyRef.Name)
		}

		got = withoutPortScopedSettings(attached, port, portScopedPolicy.AppliesToTCPFilterChain)
		assert.Equal(t, []string{"chain-only", "port-and-tcp", "invalid-port-only"}, policyNames(got),
			"for a TCP filter chain, the policy with tcpSettings stays instead")

		assert.Len(t, attached.Policies[listenerPolicyGK], 5, "the input is not changed")
		assert.Equal(t, portAndChain, attached.Policies[listenerPolicyGK][1].PolicyIr, "nor are its policies")
	})
}

func TestPortScopedReport(t *testing.T) {
	ancestor := gwv1.ParentReference{Kind: new(gwv1.Kind("Gateway")), Namespace: new(gwv1.Namespace("default")), Name: "gw"}
	accepted := func(t *testing.T, rm reports.ReportMap, name string) *metav1.Condition {
		t.Helper()
		pr := rm.PolicyReport(sdkreporter.PolicyKey{Group: listenerPolicyGK.Group, Kind: listenerPolicyGK.Kind, Namespace: "default", Name: name})
		if pr == nil {
			return nil
		}
		report, ok := pr.AncestorRef(ancestor).(*reports.AncestorRefReport)
		require.True(t, ok)
		return meta.FindStatusCondition(report.Conditions, string(shared.PolicyConditionAccepted))
	}
	portOnly := stubPolicyIR{portScoped: []string{"proxyProtocol", "tcpKeepalive"}}
	portAndChain := stubPolicyIR{portScoped: []string{"proxyProtocol"}, http: true}
	https := portScopedPolicy.AppliesToHTTPFilterChain

	t.Run("names the settings and the listeners once, whatever order the listeners come in", func(t *testing.T) {
		listeners := []string{"https-b", "https-a", "https-c"}
		var messages []string
		for range 2 {
			var report portScopedReport
			for _, listener := range listeners {
				policy := portAndChain
				if listener == "https-c" {
					policy.portScoped = []string{"tcpKeepalive"}
				}
				report.addPortSharer(attachedListenerPolicies(listenerPolicyAtt("multi", listener, policy)), ancestor, listener, 8443, https)
			}
			rm := reports.NewReportMap()
			report.report(reports.NewReporter(&rm), ir.Gateway{})
			cond := accepted(t, rm, "multi")
			require.NotNil(t, cond)
			assert.Equal(t, metav1.ConditionTrue, cond.Status)
			assert.Equal(t, string(shared.PolicyReasonPartiallyValid), cond.Reason)
			messages = append(messages, cond.Message)
			slices.Reverse(listeners)
		}
		assert.Equal(t, messages[0], messages[1])
		assert.Contains(t, messages[0], "Not applied: proxyProtocol on listeners https-a, https-b; tcpKeepalive on listener https-c. ")
	})

	t.Run("a listener that owns its port does not apply a policy without settings for it", func(t *testing.T) {
		var report portScopedReport
		report.addPortSharer(attachedListenerPolicies(listenerPolicyAtt("unused", "https", stubPolicyIR{portScoped: []string{"proxyProtocol"}})),
			ancestor, "https", 8443, https)
		// For port 8080 the policy has no port-scoped setting, and nothing for an HTTP filter chain.
		report.addPortOwner(attachedListenerPolicies(listenerPolicyAtt("unused", "http", stubPolicyIR{tcp: true})), ancestor, 8080, https)
		rm := reports.NewReportMap()
		report.report(reports.NewReporter(&rm), ir.Gateway{})
		cond := accepted(t, rm, "unused")
		require.NotNil(t, cond)
		assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
	})

	t.Run("a policy that a listener owning its port applies is partially valid", func(t *testing.T) {
		var report portScopedReport
		report.addPortSharer(attachedListenerPolicies(listenerPolicyAtt("both", "https", portOnly)), ancestor, "https", 8443, https)
		report.addPortOwner(attachedListenerPolicies(listenerPolicyAtt("both", "http", portOnly)), ancestor, 8080, https)
		rm := reports.NewReportMap()
		report.report(reports.NewReporter(&rm), ir.Gateway{})
		cond := accepted(t, rm, "both")
		require.NotNil(t, cond)
		assert.Equal(t, string(shared.PolicyReasonPartiallyValid), cond.Reason)
		assert.Contains(t, cond.Message, "proxyProtocol, tcpKeepalive on listener https.")
	})

	t.Run("a policy of which nothing is applied is invalid", func(t *testing.T) {
		var report portScopedReport
		report.addPortSharer(attachedListenerPolicies(
			listenerPolicyAtt("port-only", "https", portOnly),
			listenerPolicyAtt("chain-only", "https", createdAt(100)),
			listenerPolicyAtt("invalid", "https", portOnly, errors.New("broken")),
		), ancestor, "https", 8443, https)
		rm := reports.NewReportMap()
		report.report(reports.NewReporter(&rm), ir.Gateway{})
		cond := accepted(t, rm, "port-only")
		require.NotNil(t, cond)
		assert.Equal(t, metav1.ConditionFalse, cond.Status)
		assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
		assert.Nil(t, accepted(t, rm, "chain-only"), "a policy without port-scoped settings is not reported")
		assert.Nil(t, accepted(t, rm, "invalid"), "a policy with errors is reported as invalid, elsewhere")
	})

	t.Run("a policy that also targets the whole Gateway is not reported", func(t *testing.T) {
		var report portScopedReport
		att := listenerPolicyAtt("gateway-wide-too", "https", portAndChain)
		report.addPortSharer(attachedListenerPolicies(att), ancestor, "https", 8443, https)
		rm := reports.NewReportMap()
		report.report(reports.NewReporter(&rm), ir.Gateway{AttachedListenerPolicies: attachedListenerPolicies(att)})
		assert.Nil(t, accepted(t, rm, "gateway-wide-too"), "the Gateway-wide attachment applies its port-scoped settings")
	})

	t.Run("a nil report collects nothing", func(t *testing.T) {
		var report *portScopedReport
		report.addPortOwner(attachedListenerPolicies(listenerPolicyAtt("p", "a", portOnly)), ancestor, 8080, https)
		report.addPortSharer(attachedListenerPolicies(listenerPolicyAtt("p", "a", portOnly)), ancestor, "a", 8443, https)
		rm := reports.NewReportMap()
		report.report(reports.NewReporter(&rm), ir.Gateway{})
		assert.Nil(t, accepted(t, rm, "p"))
	})
}

func TestPortScopedListenerPolicies(t *testing.T) {
	attached := attachedListenerPolicies(
		listenerPolicyAtt("chain-only", "tcp", stubPolicyIR{tcp: true}),
		listenerPolicyAtt("port-and-chain", "tcp", stubPolicyIR{portScoped: []string{"tcpKeepalive"}, tcp: true}),
		listenerPolicyAtt("port-only", "tcp", stubPolicyIR{portScoped: []string{"proxyProtocol"}}),
		listenerPolicyAtt("invalid", "tcp", stubPolicyIR{portScoped: []string{"proxyProtocol"}}, errors.New("broken")),
	)
	assert.Equal(t, []string{"port-and-chain", "port-only"}, policyNames(portScopedListenerPolicies(attached, 8000)),
		"only valid policies with port-scoped settings configure the Envoy listener")
	assert.Empty(t, portScopedListenerPolicies(attachedListenerPolicies(), 8000).Policies)
}

func TestReportInvalidListenerPolicies(t *testing.T) {
	ancestor := gwv1.ParentReference{Name: "gw"}
	rm := reports.NewReportMap()
	reportInvalidListenerPolicies(reports.NewReporter(&rm), ancestor, attachedListenerPolicies(
		listenerPolicyAtt("valid", "a", createdAt(100)),
		listenerPolicyAtt("invalid", "a", createdAt(200), errors.New("broken")),
	))

	assert.Nil(t, rm.PolicyReport(sdkreporter.PolicyKey{Group: listenerPolicyGK.Group, Kind: listenerPolicyGK.Kind, Namespace: "default", Name: "valid"}),
		"a valid policy is reported where it is applied")
	pr := rm.PolicyReport(sdkreporter.PolicyKey{Group: listenerPolicyGK.Group, Kind: listenerPolicyGK.Kind, Namespace: "default", Name: "invalid"})
	require.NotNil(t, pr)
	report, ok := pr.AncestorRef(ancestor).(*reports.AncestorRefReport)
	require.True(t, ok)
	cond := meta.FindStatusCondition(report.Conditions, string(shared.PolicyConditionAccepted))
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, string(shared.PolicyReasonInvalid), cond.Reason)
	assert.Equal(t, "broken", cond.Message)
}
