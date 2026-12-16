package matchers_test

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

func TestJSONContains(t *testing.T) {
	tests := []struct {
		name     string
		expected []byte
		result   bool
	}{
		{"empty map", []byte(`{}`), true},
		{"has a:b", []byte(`{"a": "b"}`), true},
		{"does not have a:c", []byte(`{"a": "c"}`), false},
		{"has d.e:f", []byte(`{"d": {"e": 42}}`), true},
		{"does not have d.e:bad", []byte(`{"d": {"e": "bad"}}`), false},
		{"has g.h:i", []byte(`{"g": {"h": "i"}}`), true},
		{"has g object", []byte(`{"g": {}}`), true},
		{"has g.j:k", []byte(`{"g": {"l": 9}}`), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			actual := []byte(`{"a": "b", "d": {"e": 42}, "g": {"h": "i", "j": "k"}}`)

			if tt.result {
				g.Expect(actual).Should(matchers.JSONContains(tt.expected))
			} else {
				g.Expect(actual).ShouldNot(matchers.JSONContains(tt.expected))
			}
		})
	}
}
