package ir

import (
	"slices"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestComparePolicyPrecedence(t *testing.T) {
	older := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	att := func(name string, weight int32, created time.Time) PolicyAtt {
		return PolicyAtt{
			PolicyIr:         mockPolicyIR{time: created},
			PolicyRef:        &AttachedPolicyRef{Group: "gateway.kgateway.dev", Kind: "BackendConfigPolicy", Namespace: "default", Name: name},
			PrecedenceWeight: weight,
		}
	}

	tests := []struct {
		name       string
		policies   []PolicyAtt
		wantWinner string
	}{
		{
			name:       "equal weights: older wins",
			policies:   []PolicyAtt{att("newer", 0, newer), att("older", 0, older)},
			wantWinner: "older",
		},
		{
			name:       "equal weights and creation time: ref breaks the tie",
			policies:   []PolicyAtt{att("zzz", 0, older), att("aaa", 0, older)},
			wantWinner: "aaa",
		},
		{
			name:       "higher weight wins over an older policy",
			policies:   []PolicyAtt{att("default", 0, older), att("override", 10, newer)},
			wantWinner: "override",
		},
		{
			name:       "negative weight ranks a default below unannotated policies",
			policies:   []PolicyAtt{att("aaa-default", -10, older), att("zzz-plain", 0, newer)},
			wantWinner: "zzz-plain",
		},
		{
			name:       "issue 15262: lower-weight older default loses to higher-weight override",
			policies:   []PolicyAtt{att("aaa-default", -10, older), att("zzz-override", 10, older)},
			wantWinner: "zzz-override",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			sorted := slices.Clone(tt.policies)
			slices.SortStableFunc(sorted, ComparePolicyPrecedence)
			winner := sorted[0]
			g.Expect(winner.PolicyRef.Name).To(gomega.Equal(tt.wantWinner), "first after sorting")

			// The comparator must agree with the winner in both argument orders.
			for _, p := range tt.policies {
				if p.PolicyRef.Name == tt.wantWinner {
					continue
				}
				g.Expect(ComparePolicyPrecedence(winner, p)).To(gomega.Equal(-1), "winner sorts before %s", p.PolicyRef.Name)
				g.Expect(ComparePolicyPrecedence(p, winner)).To(gomega.Equal(1), "%s sorts after winner", p.PolicyRef.Name)
			}
		})
	}
}

// TestComparePolicyPrecedenceAcrossKinds checks the comparator is a consistent ordering when
// policies of several kinds are sorted together: weight is compared regardless of kind, so
// a higher-weight policy cannot lose to an older one through a policy of another kind.
func TestComparePolicyPrecedenceAcrossKinds(t *testing.T) {
	g := gomega.NewWithT(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	att := func(kind, name string, weight int32, created time.Time) PolicyAtt {
		return PolicyAtt{
			GroupKind:        schema.GroupKind{Group: "gateway.kgateway.dev", Kind: kind},
			PolicyIr:         mockPolicyIR{time: created},
			PolicyRef:        &AttachedPolicyRef{Group: "gateway.kgateway.dev", Kind: kind, Namespace: "default", Name: name},
			PrecedenceWeight: weight,
		}
	}
	a := att("ListenerPolicy", "a-high", 10, base.Add(3*time.Second))
	b := att("TrafficPolicy", "b-traffic", 0, base.Add(2*time.Second))
	c := att("ListenerPolicy", "c-low", 0, base.Add(1*time.Second))

	pols := []PolicyAtt{c, b, a}
	slices.SortStableFunc(pols, ComparePolicyPrecedence)

	names := make([]string, 0, len(pols))
	for _, p := range pols {
		names = append(names, p.PolicyRef.Name)
	}
	g.Expect(names).To(gomega.Equal([]string{"a-high", "c-low", "b-traffic"}))
}

// TestWinnerPolicyIndexByCreationTimeAndRefIgnoresWeight checks the Gateway API ordering,
// which BackendTLSPolicy must follow, is not affected by kgateway.dev/policy-weight.
func TestWinnerPolicyIndexByCreationTimeAndRefIgnoresWeight(t *testing.T) {
	g := gomega.NewWithT(t)
	older := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	att := func(name string, weight int32, created time.Time) PolicyAtt {
		return PolicyAtt{
			PolicyIr:         mockPolicyIR{time: created},
			PolicyRef:        &AttachedPolicyRef{Group: "gateway.networking.k8s.io", Kind: "BackendTLSPolicy", Namespace: "default", Name: name},
			PrecedenceWeight: weight,
		}
	}

	byAge := []PolicyAtt{att("newer", 10, older.Add(time.Hour)), att("older", -10, older)}
	g.Expect(byAge[WinnerPolicyIndexByCreationTimeAndRef(byAge)].PolicyRef.Name).To(gomega.Equal("older"))

	byName := []PolicyAtt{att("foo-baz", 10, older), att("foo-bar", 0, older)}
	g.Expect(byName[WinnerPolicyIndexByCreationTimeAndRef(byName)].PolicyRef.Name).To(gomega.Equal("foo-bar"))
}
