package namespaces_test

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/namespaces"
)

var allNamespaces = [][]string{nil, {}, {""}}

func TestAllNamespaces(t *testing.T) {
	t.Run("should consider empty list as all namespaces", func(t *testing.T) {
		g := NewWithT(t)
		for _, testCase := range allNamespaces {
			g.Expect(namespaces.AllNamespaces(testCase)).To(BeTrue())
		}
	})

	t.Run("should consider list with empty namespace as all namespaces", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(namespaces.AllNamespaces([]string{""})).To(BeTrue())
	})

	t.Run("should not consider non empty list as all namespaces", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(namespaces.AllNamespaces([]string{"test"})).To(BeFalse())
	})
}

func TestProcessWatchNamespaces(t *testing.T) {
	t.Run("should not change all namespaces", func(t *testing.T) {
		g := NewWithT(t)
		for _, testCase := range allNamespaces {
			g.Expect(namespaces.ProcessWatchNamespaces(testCase, "test")).To(Equal(testCase))
		}
	})

	t.Run("should add write namespace if not there", func(t *testing.T) {
		g := NewWithT(t)
		ns := []string{"ns1"}
		g.Expect(namespaces.ProcessWatchNamespaces(ns, "test")).To(Equal([]string{"ns1", "test"}))
	})

	t.Run("should not add write namespace if already there", func(t *testing.T) {
		g := NewWithT(t)
		ns := []string{"ns1"}
		g.Expect(namespaces.ProcessWatchNamespaces(ns, "ns1")).To(Equal([]string{"ns1"}))
	})
}
