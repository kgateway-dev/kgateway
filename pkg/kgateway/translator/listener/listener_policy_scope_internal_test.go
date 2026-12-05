package listener

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

type stubPolicyIR struct{ ct time.Time }

func (s stubPolicyIR) CreationTime() time.Time { return s.ct }

func (s stubPolicyIR) Equals(in any) bool {
	other, ok := in.(stubPolicyIR)
	return ok && s.ct.Equal(other.ct)
}

func listenerPolicyAtt(name, section string, created int64, errs ...error) ir.PolicyAtt {
	return ir.PolicyAtt{
		GroupKind: listenerPolicyGK,
		PolicyIr:  stubPolicyIR{ct: time.Unix(created, 0)},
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

func policyNames(pols []ir.PolicyAtt) []string {
	names := make([]string, 0, len(pols))
	for _, pol := range pols {
		names = append(names, pol.PolicyRef.Name)
	}
	return names
}

func TestSharedListenerPolicies(t *testing.T) {
	listenerA := []ir.PolicyAtt{listenerPolicyAtt("newer", "a", 200), listenerPolicyAtt("both", "a", 300)}
	listenerB := []ir.PolicyAtt{listenerPolicyAtt("older", "b", 100), listenerPolicyAtt("both", "b", 300)}

	want := []string{"older", "newer", "both"}
	assert.Equal(t, want, policyNames(sharedListenerPolicies([][]ir.PolicyAtt{listenerA, listenerB})),
		"policies are ordered oldest first, and a policy targeting both listeners is listed once")
	assert.Equal(t, want, policyNames(sharedListenerPolicies([][]ir.PolicyAtt{listenerB, listenerA})),
		"the order of the listeners does not change the order of the policies")
}

func TestWithoutValidListenerPolicies(t *testing.T) {
	trafficPolicyGK := schema.GroupKind{Group: "gateway.kgateway.dev", Kind: "TrafficPolicy"}
	trafficPolicy := ir.PolicyAtt{GroupKind: trafficPolicyGK, PolicyIr: stubPolicyIR{}}
	attached := ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{
		listenerPolicyGK: {
			listenerPolicyAtt("valid", "a", 100),
			listenerPolicyAtt("invalid", "a", 200, errors.New("broken")),
		},
		trafficPolicyGK: {trafficPolicy},
	}}

	got := withoutValidListenerPolicies(attached)
	assert.Equal(t, []string{"invalid"}, policyNames(got.Policies[listenerPolicyGK]),
		"a ListenerPolicy with errors stays, to replace the listener's virtual hosts")
	assert.Len(t, got.Policies[trafficPolicyGK], 1, "other policies stay")
	assert.Len(t, attached.Policies[listenerPolicyGK], 2, "the input is not changed")

	assert.Equal(t, []string{"valid"}, policyNames(validListenerPolicies(attached)))
}
