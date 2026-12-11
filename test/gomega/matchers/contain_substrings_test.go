package matchers_test

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

func TestContainSubstrings(t *testing.T) {
	const actualString = "this is the string"

	t.Run("contains substrings", func(t *testing.T) {
		tests := []struct {
			name               string
			expectedSubstrings []string
		}{
			{"empty list", []string{}},
			{"empty string", []string{""}},
			{"single substring", []string{"this"}},
			{"multiple substrings", []string{"the", "is", "this"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				g := NewWithT(t)
				g.Expect(actualString).To(matchers.ContainSubstrings(tt.expectedSubstrings))
			})
		}
	})

	t.Run("does not contain substrings", func(t *testing.T) {
		tests := []struct {
			name               string
			expectedSubstrings []string
		}{
			{"missing substring", []string{"missing"}},
			{"substring and missing substring", []string{"this", "missing"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				g := NewWithT(t)
				g.Expect(actualString).NotTo(matchers.ContainSubstrings(tt.expectedSubstrings))
			})
		}
	})
}
