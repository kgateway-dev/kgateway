package ir

import (
	"testing"
	"time"

	"github.com/onsi/gomega"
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
			winner := tt.policies[WinnerPolicyIndex(tt.policies)]
			g.Expect(winner.PolicyRef.Name).To(gomega.Equal(tt.wantWinner), "WinnerPolicyIndex")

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
