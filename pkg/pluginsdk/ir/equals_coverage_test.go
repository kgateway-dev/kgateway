package ir

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/test/testutils/equalstest"
)

// TestEndpointsForBackendEqualsCoversEndpoints pins why LbEps is +noKrtEquals:
// every change to the endpoint set must move epsEqualityHash or endpointCount.
func TestEndpointsForBackendEqualsCoversEndpoints(t *testing.T) {
	zoneA := PodLocality{Region: "r", Zone: "a"}
	build := func(l PodLocality, emd EndpointWithMd) EndpointsForBackend {
		e := NewEndpointsForBackend(epsBackend("svc"))
		e.Add(l, emd)
		return *e
	}
	base := build(zoneA, testEndpointWithMd(1))

	otherLabels := testEndpointWithMd(1)
	otherLabels.EndpointMd.Labels = map[string]string{"i": "other"}
	twoEndpoints := build(zoneA, testEndpointWithMd(1))
	twoEndpoints.Add(zoneA, testEndpointWithMd(2))

	cases := map[string]EndpointsForBackend{
		"different address":         build(zoneA, testEndpointWithMd(2)),
		"different locality":        build(PodLocality{Region: "r", Zone: "b"}, testEndpointWithMd(1)),
		"different endpoint labels": build(zoneA, otherLabels),
		"extra endpoint":            twoEndpoints,
		"no endpoints":              *NewEndpointsForBackend(epsBackend("svc")),
	}
	if !base.Equals(build(zoneA, testEndpointWithMd(1))) {
		t.Fatal("identical endpoint sets compared unequal")
	}
	for name, other := range cases {
		if base.Equals(other) {
			t.Errorf("%s: Equals returned true; LbEps changes must be observed through the equality hash", name)
		}
	}
}

func basePolicyWrapper() PolicyWrapper {
	return PolicyWrapper{
		ObjectSource: ObjectSource{Group: "example.com", Kind: "MyPolicy", Namespace: "default", Name: "p"},
		Policy:       &metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "uid-1", Generation: 1},
		Errors:       []error{errors.New("base error")},
		PolicyIR:     &harnessTestPolicyIR{val: "base"},
		TargetRefs: []PolicyRef{{
			Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Name: "r", SectionName: "s",
			MatchLabels: map[string]string{"app": "a"},
		}},
		PrecedenceWeight: 1,
	}
}

func TestHarnessPolicyWrapperEquals(t *testing.T) {
	cases := []equalstest.Case[PolicyWrapper]{
		{Field: "ObjectSource", Mutate: func(p *PolicyWrapper) { p.ObjectSource = ObjectSource{Kind: "Other", Name: "other"} }},
		{Field: "Group", Mutate: func(p *PolicyWrapper) { p.Group = "other.io" }},
		{Field: "Kind", Mutate: func(p *PolicyWrapper) { p.Kind = "Other" }},
		{Field: "Namespace", Mutate: func(p *PolicyWrapper) { p.Namespace = "other" }},
		{Field: "Name", Mutate: func(p *PolicyWrapper) { p.Name = "other" }},
		{Field: "Policy", Mutate: func(p *PolicyWrapper) {
			p.Policy = &metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "uid-1", Generation: 2}
		}},
		{Field: "Errors", Mutate: func(p *PolicyWrapper) { p.Errors = []error{errors.New("other error")} }},
		{Field: "PolicyIR", Mutate: func(p *PolicyWrapper) { p.PolicyIR = &harnessTestPolicyIR{val: "other"} }},
		{Field: "TargetRefs", Mutate: func(p *PolicyWrapper) { p.TargetRefs[0].MatchLabels = map[string]string{"app": "b"} }},
		{Field: "PrecedenceWeight", Mutate: func(p *PolicyWrapper) { p.PrecedenceWeight = 2 }},
	}
	equalstest.Run(t, basePolicyWrapper, func(a, b PolicyWrapper) bool { return a.Equals(b) }, cases, nil)
}

func TestPolicyRefEquals(t *testing.T) {
	base := func() PolicyRef {
		return PolicyRef{Group: "g", Kind: "k", Name: "n", SectionName: "s", MatchLabels: map[string]string{"a": "1"}}
	}
	cases := []equalstest.Case[PolicyRef]{
		{Field: "Group", Mutate: func(r *PolicyRef) { r.Group = "x" }},
		{Field: "Kind", Mutate: func(r *PolicyRef) { r.Kind = "x" }},
		{Field: "Name", Mutate: func(r *PolicyRef) { r.Name = "x" }},
		{Field: "SectionName", Mutate: func(r *PolicyRef) { r.SectionName = "x" }},
		{Field: "MatchLabels", Mutate: func(r *PolicyRef) { r.MatchLabels = map[string]string{"a": "2"} }},
	}
	equalstest.Run(t, base, PolicyRef.Equals, cases, nil)
}
