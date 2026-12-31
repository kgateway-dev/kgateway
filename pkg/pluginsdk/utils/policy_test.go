package utils

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
)

func TestParsePrecedenceWeightAnnotation(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		expected    int32
		expectError bool
	}{
		{
			name:        "No annotation",
			annotations: map[string]string{},
			expected:    0,
			expectError: false,
		},
		{
			name: "Valid positive weight",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "100",
			},
			expected:    100,
			expectError: false,
		},
		{
			name: "Valid negative weight",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "-50",
			},
			expected:    -50,
			expectError: false,
		},
		{
			name: "Valid zero weight",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "0",
			},
			expected:    0,
			expectError: false,
		},
		{
			name: "Invalid non-numeric value",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "invalid",
			},
			expected:    0,
			expectError: true,
		},
		{
			name: "Invalid decimal value",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "100.5",
			},
			expected:    0,
			expectError: true,
		},
		{
			name: "Empty string value",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "",
			},
			expected:    0,
			expectError: true,
		},
		{
			name: "Value too large for int32",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "2147483648", // int32 max + 1
			},
			expected:    0,
			expectError: true,
		},
		{
			name: "Value too small for int32",
			annotations: map[string]string{
				apiannotations.RoutePrecedenceWeight: "-2147483649", // int32 min - 1
			},
			expected:    0,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := assert.New(t)

			weight, err := ParsePrecedenceWeightAnnotation(tt.annotations, apiannotations.RoutePrecedenceWeight)

			if tt.expectError {
				a.Error(err)
				a.Equal(int32(0), weight)
				return
			}
			a.NoError(err)
			a.Equal(tt.expected, weight)
		})
	}
}

func TestPolicyPrecedenceWeight(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		expected    int32
		expectedErr string
	}{
		{
			name:     "no annotations",
			expected: 0,
		},
		{
			name:        "other annotations only",
			annotations: map[string]string{apiannotations.RoutePrecedenceWeight: "5"},
			expected:    0,
		},
		{
			name:        "positive weight",
			annotations: map[string]string{apiannotations.PolicyPrecedenceWeight: "10"},
			expected:    10,
		},
		{
			name:        "negative weight",
			annotations: map[string]string{apiannotations.PolicyPrecedenceWeight: "-10"},
			expected:    -10,
		},
		{
			name:        "invalid weight",
			annotations: map[string]string{apiannotations.PolicyPrecedenceWeight: "high"},
			expected:    0,
			expectedErr: "invalid value for annotation kgateway.dev/policy-weight: high; must be a valid integer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			obj := &metav1.ObjectMeta{Name: "pol", Namespace: "default", Annotations: tt.annotations}

			weight, err := PolicyPrecedenceWeight(obj)

			if tt.expectedErr != "" {
				g.Expect(err).To(gomega.MatchError(tt.expectedErr))
			} else {
				g.Expect(err).NotTo(gomega.HaveOccurred())
			}
			g.Expect(weight).To(gomega.Equal(tt.expected))
		})
	}
}
