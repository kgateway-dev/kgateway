package krtcollections

import (
	"slices"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

type timedPolicyIR struct {
	// +noKrtEquals
	created time.Time
}

func (p timedPolicyIR) CreationTime() time.Time { return p.created }

func (p timedPolicyIR) Equals(_ any) bool { return false }

func TestCompareAttachedPolicies(t *testing.T) {
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	att := func(kind, name string, weight int32, created time.Time) ir.PolicyAtt {
		return ir.PolicyAtt{
			GroupKind:        schema.GroupKind{Group: "gateway.kgateway.dev", Kind: kind},
			PolicyIr:         timedPolicyIR{created: created},
			PolicyRef:        &ir.AttachedPolicyRef{Group: "gateway.kgateway.dev", Kind: kind, Namespace: "default", Name: name},
			PrecedenceWeight: weight,
		}
	}

	tests := []struct {
		name     string
		policies []ir.PolicyAtt
		want     []string
	}{
		{
			// The ref key must not end with a separator: with "foo/" against "foo-bar/",
			// '-' sorts before '/' and foo-bar would win, unlike before weights were added.
			name: "tie on weight and creation time: a name that prefixes another sorts first",
			policies: []ir.PolicyAtt{
				att("ListenerPolicy", "foo-bar", 0, base),
				att("ListenerPolicy", "foo", 0, base),
			},
			want: []string{"foo", "foo-bar"},
		},
		{
			name: "tie on weight: older sorts first",
			policies: []ir.PolicyAtt{
				att("ListenerPolicy", "aaa", 0, base.Add(time.Second)),
				att("ListenerPolicy", "zzz", 0, base),
			},
			want: []string{"zzz", "aaa"},
		},
		{
			name: "higher weight sorts before an older policy",
			policies: []ir.PolicyAtt{
				att("ListenerPolicy", "default", -10, base),
				att("ListenerPolicy", "override", 10, base.Add(time.Second)),
			},
			want: []string{"override", "default"},
		},
		{
			// Comparing weight only within a kind made this a cycle (c-high < a-low by
			// weight, a-low < b-traffic < c-high by age) and the stable sort kept a-low first.
			name: "weight is compared across kinds",
			policies: []ir.PolicyAtt{
				att("ListenerPolicy", "a-low", 0, base.Add(1*time.Second)),
				att("TrafficPolicy", "b-traffic", 0, base.Add(2*time.Second)),
				att("ListenerPolicy", "c-high", 10, base.Add(3*time.Second)),
			},
			want: []string{"c-high", "a-low", "b-traffic"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			pols := slices.Clone(tt.policies)
			slices.SortStableFunc(pols, compareAttachedPolicies)
			names := make([]string, 0, len(pols))
			for _, p := range pols {
				names = append(names, p.PolicyRef.Name)
			}
			g.Expect(names).To(gomega.Equal(tt.want))
		})
	}
}
