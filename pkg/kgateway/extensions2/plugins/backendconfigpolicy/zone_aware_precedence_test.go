package backendconfigpolicy

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/endpoints"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// TestProcessEndpointsZoneAwareFollowsMergePrecedence checks that the endpoint plugin applies
// zone-aware routing only when the policy that provides the effective loadBalancer field, by
// the same precedence as cluster translation (mergePolicies), is zone-aware. A losing policy
// must not clear the Service's trafficDistribution.
func TestProcessEndpointsZoneAwareFollowsMergePrecedence(t *testing.T) {
	older := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)

	type lb int
	const (
		noLB lb = iota
		plainLB
		zoneAwareLB
	)
	policy := func(name string, weight int32, created time.Time, l lb, errored bool) ir.PolicyAtt {
		polIR := &BackendConfigPolicyIR{ct: created}
		switch l {
		case plainLB:
			polIR.loadBalancerConfig = &LoadBalancerConfigIR{}
		case zoneAwareLB:
			polIR.loadBalancerConfig = &LoadBalancerConfigIR{hasZoneAware: true}
		}
		att := ir.PolicyAtt{
			GroupKind:  wellknown.BackendConfigPolicyGVK.GroupKind(),
			Generation: 1,
			PolicyRef: &ir.AttachedPolicyRef{
				Group:     wellknown.BackendConfigPolicyGVK.Group,
				Kind:      wellknown.BackendConfigPolicyGVK.Kind,
				Namespace: "default",
				Name:      name,
			},
			PolicyIr:         polIR,
			PrecedenceWeight: weight,
		}
		if errored {
			att.Errors = []error{errors.New("invalid")}
		}
		return att
	}
	run := func(policies ...ir.PolicyAtt) (uint64, wellknown.TrafficDistribution) {
		inputs := endpoints.EndpointsInputs{
			EndpointsForBackend: ir.EndpointsForBackend{
				UpstreamResourceName: "/Service/default/httpbin:8080",
				TrafficDistribution:  wellknown.TrafficDistributionPreferSameZone,
				AttachedPolicies: ir.AttachedPolicies{
					Policies: map[schema.GroupKind][]ir.PolicyAtt{
						wellknown.BackendConfigPolicyGVK.GroupKind(): policies,
					},
				},
			},
		}
		resolver := endpoints.NewEndpointInputsResolver(inputs)
		plugin := backendConfigEndpointPlugin{}
		hash := plugin.processEndpoints(krt.TestingDummyContext{}, context.Background(), ir.UniquelyConnectedClient{}, resolver)
		return hash, resolver.Inputs().EndpointsForBackend.TrafficDistribution
	}

	zoneAwareDefault := policy("default", -10, older, zoneAwareLB, false)
	plainDefault := policy("default", -10, older, plainLB, false)
	zoneAwareOverride := policy("override", 10, newer, zoneAwareLB, false)
	plainOverride := policy("override", 10, newer, plainLB, false)

	tests := []struct {
		name          string
		policies      []ir.PolicyAtt
		wantZoneAware bool
		// wantHashOf is the policy whose hash the plugin must return when zone-aware applies.
		wantHashOf ir.PolicyAtt
	}{
		{
			name:     "zone-aware default loses loadBalancer to a plain override",
			policies: []ir.PolicyAtt{zoneAwareDefault, plainOverride},
		},
		{
			name:          "zone-aware override beats a plain default",
			policies:      []ir.PolicyAtt{plainDefault, zoneAwareOverride},
			wantZoneAware: true,
			wantHashOf:    zoneAwareOverride,
		},
		{
			name:          "zone-aware default alone",
			policies:      []ir.PolicyAtt{zoneAwareDefault},
			wantZoneAware: true,
			wantHashOf:    zoneAwareDefault,
		},
		{
			name:          "override without loadBalancer leaves the default's zone-aware config in effect",
			policies:      []ir.PolicyAtt{zoneAwareDefault, policy("override", 10, newer, noLB, false)},
			wantZoneAware: true,
			wantHashOf:    zoneAwareDefault,
		},
		{
			name:     "equal weight: the older policy provides loadBalancer",
			policies: []ir.PolicyAtt{policy("newer", 0, newer, zoneAwareLB, false), policy("older", 0, older, plainLB, false)},
		},
		{
			// mergePolicies applies nothing when any attached policy has errors, so the
			// cluster gets no BackendConfigPolicy config and endpoints must not either.
			name:     "any errored policy: no zone-aware routing, as in the merge",
			policies: []ir.PolicyAtt{zoneAwareDefault, policy("override", 10, newer, plainLB, true)},
		},
		{
			name:     "errored zone-aware policy alone",
			policies: []ir.PolicyAtt{policy("default", -10, older, zoneAwareLB, true)},
		},
	}

	for _, tt := range tests {
		for _, order := range []string{"given order", "reversed"} {
			t.Run(tt.name+"/"+order, func(t *testing.T) {
				g := gomega.NewWithT(t)
				pols := slices.Clone(tt.policies)
				if order == "reversed" {
					slices.Reverse(pols)
				}

				hash, td := run(pols...)

				// The endpoint hook must agree with the cluster merge on the effective loadBalancer.
				merged, ok := mergePolicies(pols).PolicyIr.(*BackendConfigPolicyIR)
				g.Expect(ok).To(gomega.BeTrue())
				mergedZoneAware := merged.loadBalancerConfig != nil && merged.loadBalancerConfig.hasZoneAware
				g.Expect(mergedZoneAware).To(gomega.Equal(tt.wantZoneAware), "mergePolicies picks the same loadBalancer")

				if !tt.wantZoneAware {
					g.Expect(hash).To(gomega.BeZero())
					g.Expect(td).To(gomega.Equal(wellknown.TrafficDistributionPreferSameZone), "trafficDistribution must be left alone")
					return
				}
				g.Expect(td).To(gomega.Equal(wellknown.TrafficDistributionAny))
				wantHash, _ := run(tt.wantHashOf)
				g.Expect(hash).To(gomega.Equal(wantHash), "hash must come from the winning policy")
			})
		}
	}
}
