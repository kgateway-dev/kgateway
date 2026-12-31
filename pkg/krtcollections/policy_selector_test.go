package krtcollections

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/onsi/gomega"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	pluginsdkutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
)

func TestSelectorMatches(t *testing.T) {
	tests := []struct {
		name         string
		matchLabels  map[string]string
		targetLabels map[string]string
		want         bool
	}{
		{name: "empty selector, unlabelled target", matchLabels: map[string]string{}, targetLabels: nil, want: true},
		{name: "nil selector, unlabelled target", matchLabels: nil, targetLabels: nil, want: true},
		{name: "empty selector, labelled target", matchLabels: map[string]string{}, targetLabels: map[string]string{"team": "a"}, want: true},
		{name: "subset match", matchLabels: map[string]string{"team": "a"}, targetLabels: map[string]string{"team": "a", "env": "prod"}, want: true},
		{name: "value mismatch", matchLabels: map[string]string{"team": "a"}, targetLabels: map[string]string{"team": "b"}, want: false},
		{name: "missing key", matchLabels: map[string]string{"team": "a"}, targetLabels: map[string]string{"env": "prod"}, want: false},
		{name: "empty value requires present key", matchLabels: map[string]string{"team": ""}, targetLabels: nil, want: false},
		{name: "empty value matches present empty key", matchLabels: map[string]string{"team": ""}, targetLabels: map[string]string{"team": ""}, want: true},
		{name: "labelled selector, unlabelled target", matchLabels: map[string]string{"team": "a"}, targetLabels: nil, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			g.Expect(selectorMatches(tc.matchLabels, tc.targetLabels)).To(gomega.Equal(tc.want))
		})
	}
}

const globalPolicyNs = "kgateway-system"

func selectorTestPolicy(ns, name string, refs ...ir.PolicyRef) ir.PolicyWrapper {
	return ir.PolicyWrapper{
		ObjectSource: ir.ObjectSource{
			Group:     wellknown.BackendConfigPolicyGVK.Group,
			Kind:      wellknown.BackendConfigPolicyGVK.Kind,
			Namespace: ns,
			Name:      name,
		},
		Policy:     &kgateway.BackendConfigPolicy{},
		PolicyIR:   fakePolicyIR{},
		TargetRefs: refs,
	}
}

func svcSelector(matchLabels map[string]string) ir.PolicyRef {
	return ir.PolicyRef{Group: "", Kind: "Service", MatchLabels: matchLabels}
}

func newSelectorTestPolicyIndex(t *testing.T, policies []ir.PolicyWrapper, globalNs string) *PolicyIndex {
	inputs := make([]any, 0, len(policies))
	for _, p := range policies {
		inputs = append(inputs, p)
	}
	mock := krttest.NewMock(t, inputs)
	policyCol := krttest.GetMockCollection[ir.PolicyWrapper](mock)
	idx := NewPolicyIndex(
		krtutil.KrtOptions{},
		sdk.ContributesPolicies{
			wellknown.BackendConfigPolicyGVK.GroupKind(): {
				Policies: policyCol,
				// Mark the plugin as a backend plugin so the backend-only lookup sees it.
				ProcessBackend: func(_ context.Context, _ ir.PolicyIR, _ ir.BackendObjectIR, _ *envoyclusterv3.Cluster) {},
			},
		},
		apisettings.Settings{GlobalPolicyNamespace: globalNs},
	)
	policyCol.WaitUntilSynced(nil)
	g := gomega.NewWithT(t)
	g.Eventually(idx.HasSynced).Should(gomega.BeTrue(), "policy index should sync")
	return idx
}

func attachedPolicyNames(atts []ir.PolicyAtt) []string {
	names := make([]string, 0, len(atts))
	for _, a := range atts {
		if a.PolicyRef != nil {
			names = append(names, a.PolicyRef.Namespace+"/"+a.PolicyRef.Name)
		}
	}
	slices.Sort(names)
	return names
}

// TestTargetSelectorAttachment covers kgateway-dev/kgateway#15263: an empty selector selects
// every target of its group and kind in scope, including targets without labels.
func TestTargetSelectorAttachment(t *testing.T) {
	policies := []ir.PolicyWrapper{
		selectorTestPolicy("gwtest", "match-all", svcSelector(map[string]string{})),
		selectorTestPolicy("gwtest", "team-a", svcSelector(map[string]string{"team": "a"})),
		selectorTestPolicy("gwtest", "by-name", ir.PolicyRef{Group: "", Kind: "Service", Name: "labeled"}),
		selectorTestPolicy("gwtest", "match-all-backends", ir.PolicyRef{
			Group:       wellknown.BackendGVK.Group,
			Kind:        wellknown.BackendGVK.Kind,
			MatchLabels: map[string]string{},
		}),
		selectorTestPolicy("other", "other-ns-match-all", svcSelector(map[string]string{})),
		selectorTestPolicy(globalPolicyNs, "global-match-all", svcSelector(map[string]string{})),
		selectorTestPolicy(globalPolicyNs, "global-team-a", svcSelector(map[string]string{"team": "a"})),
		// A policy that targets "labeled" by name and also selects every Service attaches once.
		selectorTestPolicy("gwtest", "by-name-and-selector",
			ir.PolicyRef{Group: "", Kind: "Service", Name: "labeled"},
			svcSelector(map[string]string{}),
		),
		// A ref with neither a Name nor a selector selects nothing, here or in the global namespace.
		selectorTestPolicy("gwtest", "incomplete", ir.PolicyRef{Group: "", Kind: "Service"}),
		selectorTestPolicy(globalPolicyNs, "global-incomplete", ir.PolicyRef{Group: "", Kind: "Service"}),
		// targetRefs by name in the global policy namespace stay local to it.
		selectorTestPolicy(globalPolicyNs, "global-by-name", ir.PolicyRef{Group: "", Kind: "Service", Name: "bare"}),
	}

	svcRef := func(ns, name string) ir.ObjectSource {
		return ir.ObjectSource{Group: "", Kind: "Service", Namespace: ns, Name: name}
	}

	tests := []struct {
		name         string
		globalNs     string
		target       ir.ObjectSource
		sectionName  string
		targetLabels map[string]string
		want         []string
	}{
		{
			name:         "labelled Service gets match-all, its label selector, and its name ref",
			globalNs:     globalPolicyNs,
			target:       svcRef("gwtest", "labeled"),
			targetLabels: map[string]string{"team": "a"},
			want: []string{
				"gwtest/by-name", "gwtest/by-name-and-selector", "gwtest/match-all", "gwtest/team-a",
				globalPolicyNs + "/global-match-all", globalPolicyNs + "/global-team-a",
			},
		},
		{
			name:         "unlabelled Service gets the match-all policies only",
			globalNs:     globalPolicyNs,
			target:       svcRef("gwtest", "bare"),
			targetLabels: nil,
			want:         []string{"gwtest/by-name-and-selector", "gwtest/match-all", globalPolicyNs + "/global-match-all"},
		},
		{
			name:         "unlabelled Service with an empty label map gets the match-all policies only",
			globalNs:     globalPolicyNs,
			target:       svcRef("gwtest", "bare"),
			targetLabels: map[string]string{},
			want:         []string{"gwtest/by-name-and-selector", "gwtest/match-all", globalPolicyNs + "/global-match-all"},
		},
		{
			name:         "Service in a namespace without local policies gets the global match-all policy",
			globalNs:     globalPolicyNs,
			target:       svcRef("elsewhere", "bare"),
			targetLabels: nil,
			want:         []string{globalPolicyNs + "/global-match-all"},
		},
		{
			name:         "Service in the global policy namespace is not matched twice",
			globalNs:     globalPolicyNs,
			target:       svcRef(globalPolicyNs, "bare"),
			targetLabels: nil,
			want:         []string{globalPolicyNs + "/global-by-name", globalPolicyNs + "/global-match-all"},
		},
		{
			name:         "without a global policy namespace, policies stay in their own namespace",
			globalNs:     "",
			target:       svcRef("elsewhere", "bare"),
			targetLabels: nil,
			want:         []string{},
		},
		{
			name:         "a section lookup does not match selectors without a section name",
			globalNs:     globalPolicyNs,
			target:       svcRef("gwtest", "bare"),
			sectionName:  "http",
			targetLabels: nil,
			want:         []string{},
		},
		{
			name:         "selectors only match their own kind",
			globalNs:     globalPolicyNs,
			target:       ir.ObjectSource{Group: wellknown.BackendGVK.Group, Kind: wellknown.BackendGVK.Kind, Namespace: "gwtest", Name: "bare"},
			targetLabels: nil,
			want:         []string{"gwtest/match-all-backends"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			idx := newSelectorTestPolicyIndex(t, policies, tc.globalNs)

			got := idx.GetTargetingPolicies(krt.TestingDummyContext{}, tc.target, tc.sectionName, tc.targetLabels)
			g.Expect(attachedPolicyNames(got)).To(gomega.Equal(tc.want), "GetTargetingPolicies")

			gotBackends := idx.getTargetingPoliciesForBackends(krt.TestingDummyContext{}, tc.target, tc.sectionName, tc.targetLabels, false)
			g.Expect(attachedPolicyNames(gotBackends)).To(gomega.Equal(tc.want), "getTargetingPoliciesForBackends")
		})
	}
}

func TestIsTargetSelector(t *testing.T) {
	tests := []struct {
		name string
		ref  ir.PolicyRef
		want bool
	}{
		{name: "targetRef by name", ref: ir.PolicyRef{Kind: "Service", Name: "foo"}, want: false},
		{name: "empty selector", ref: ir.PolicyRef{Kind: "Service", MatchLabels: map[string]string{}}, want: true},
		{name: "label selector", ref: ir.PolicyRef{Kind: "Service", MatchLabels: map[string]string{"team": "a"}}, want: true},
		{name: "neither name nor selector", ref: ir.PolicyRef{Kind: "Service"}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			g.Expect(isTargetSelector(tc.ref)).To(gomega.Equal(tc.want))
		})
	}
}

// TestEmptyMatchLabelsStaysASelector checks that `matchLabels: {}` survives decoding, the
// informer's DeepCopy and the conversion into ir.PolicyRef as a non-nil map, which is what
// makes it a match-all selector rather than a ref that selects nothing.
func TestEmptyMatchLabelsStaysASelector(t *testing.T) {
	g := gomega.NewWithT(t)
	var spec kgateway.BackendConfigPolicySpec
	g.Expect(json.Unmarshal([]byte(`{"targetSelectors":[{"group":"","kind":"Service","matchLabels":{}}]}`), &spec)).To(gomega.Succeed())
	copied := spec.DeepCopy()

	refs := pluginsdkutils.TargetRefsToPolicyRefs(copied.TargetRefs, copied.TargetSelectors)
	g.Expect(refs).To(gomega.HaveLen(1))
	g.Expect(refs[0].MatchLabels).NotTo(gomega.BeNil(), "matchLabels: {} must stay a non-nil map")
	g.Expect(isTargetSelector(refs[0])).To(gomega.BeTrue())
}

// TestTargetRefIndexKeys checks that targetRefs and targetSelectors are indexed under disjoint
// keys, so a target's namespace-wide selector lookup does not depend on targetRefs by name.
func TestTargetRefIndexKeys(t *testing.T) {
	g := gomega.NewWithT(t)
	idx := newSelectorTestPolicyIndex(t, []ir.PolicyWrapper{
		selectorTestPolicy("gwtest", "by-name", ir.PolicyRef{Group: "", Kind: "Service", Name: "labeled"}),
		selectorTestPolicy("gwtest", "match-all", svcSelector(map[string]string{})),
		selectorTestPolicy("gwtest", "incomplete", ir.PolicyRef{Group: "", Kind: "Service"}),
	}, "")
	pi := idx.availablePolicies[wellknown.BackendConfigPolicyGVK.GroupKind()]

	byNamespace := pi.index.Lookup(TargetRefIndexKey{Group: "", Kind: "Service", Namespace: "gwtest"})
	g.Expect(policyWrapperNames(byNamespace)).To(gomega.Equal([]string{"match-all"}), "namespace key should hold selectors only")

	byName := pi.index.Lookup(TargetRefIndexKey{Group: "", Kind: "Service", Namespace: "gwtest", Name: "labeled"})
	g.Expect(policyWrapperNames(byName)).To(gomega.Equal([]string{"by-name"}), "name key should hold targetRefs only")
}

func policyWrapperNames(ps []ir.PolicyWrapper) []string {
	names := make([]string, 0, len(ps))
	for _, p := range ps {
		names = append(names, p.Name)
	}
	slices.Sort(names)
	return names
}
