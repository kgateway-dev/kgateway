package stringutils_test

import (
	"testing"

	. "github.com/onsi/gomega"

	. "github.com/kgateway-dev/kgateway/v2/pkg/utils/stringutils"
)

func TestDeleteOneByValue(t *testing.T) {
	tests := []struct {
		name     string
		array    []string
		value    string
		expected []string
	}{
		{"Empty", []string{}, "", []string{}},
		{"Empty Array", []string{}, "one", []string{}},
		{"Empty Value", []string{"one", "two", "three"}, "", []string{"one", "two", "three"}},
		{"basic one", []string{"one", "two", "three"}, "one", []string{"two", "three"}},
		{"basic two", []string{"one", "two", "three"}, "two", []string{"one", "three"}},
		{"basic three", []string{"one", "two", "three"}, "three", []string{"one", "two"}},
		{"Only once", []string{"one", "two", "one", "three"}, "one", []string{"two", "one", "three"}},
		{"Not Found", []string{"one", "two", "three"}, "four", []string{"one", "two", "three"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(DeleteOneByValue(tt.array, tt.value)).To(Equal(tt.expected))
		})
	}
}

func TestTruncateMaxLength(t *testing.T) {
	tests := []struct {
		name   string
		val    string
		maxLen int
		want   string
	}{
		{"Smaller", "abc", 10, "abc"},
		{"Same", "abc", 3, "abc"},
		{"Longer", "abcdefgh", 3, "abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(TruncateMaxLength(tt.val, tt.maxLen)).To(Equal(tt.want))
		})
	}
}
