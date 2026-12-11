package matchers_test

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

func newConditions() []metav1.Condition {
	return []metav1.Condition{
		{
			Type:   "Ready",
			Status: metav1.ConditionTrue,
			Reason: "AllGood",
		},
		{
			Type:   "Accepted",
			Status: metav1.ConditionTrue,
			Reason: "Accepted",
		},
		{
			Type:   "Degraded",
			Status: metav1.ConditionFalse,
			Reason: "NotDegraded",
		},
	}
}

func TestHaveCondition(t *testing.T) {
	t.Run("matching conditions", func(t *testing.T) {
		t.Run("matches when condition type and status match", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).To(matchers.HaveCondition("Ready", metav1.ConditionTrue))
		})

		t.Run("matches when condition is False", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).To(matchers.HaveCondition("Degraded", metav1.ConditionFalse))
		})

		t.Run("does not match when condition type is not found", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).ToNot(matchers.HaveCondition("NonExistent", metav1.ConditionTrue))
		})

		t.Run("does not match when status differs", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).ToNot(matchers.HaveCondition("Ready", metav1.ConditionFalse))
		})
	})

	t.Run("matching with reason", func(t *testing.T) {
		t.Run("matches when type, status, and reason all match", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).To(matchers.HaveConditionWithReason("Ready", metav1.ConditionTrue, "AllGood"))
		})

		t.Run("does not match when reason differs", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newConditions()).ToNot(matchers.HaveConditionWithReason("Ready", metav1.ConditionTrue, "WrongReason"))
		})
	})

	t.Run("empty conditions", func(t *testing.T) {
		t.Run("does not match when conditions slice is empty", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect([]metav1.Condition{}).ToNot(matchers.HaveCondition("Ready", metav1.ConditionTrue))
		})
	})

	t.Run("failure messages", func(t *testing.T) {
		t.Run("provides informative failure message", func(t *testing.T) {
			g := NewWithT(t)
			conditions := newConditions()
			matcher := matchers.HaveCondition("NonExistent", metav1.ConditionTrue)
			success, _ := matcher.Match(conditions)
			g.Expect(success).To(BeFalse())
			g.Expect(matcher.FailureMessage(conditions)).To(ContainSubstring("NonExistent"))
			g.Expect(matcher.FailureMessage(conditions)).To(ContainSubstring("Ready"))
		})
	})
}

func newParentConditions() [][]metav1.Condition {
	return [][]metav1.Condition{
		{
			{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted"},
			{Type: "ResolvedRefs", Status: metav1.ConditionTrue, Reason: "ResolvedRefs"},
		},
		{
			{Type: "Accepted", Status: metav1.ConditionFalse, Reason: "Rejected"},
			{Type: "ResolvedRefs", Status: metav1.ConditionFalse, Reason: "RefNotFound"},
		},
	}
}

func TestHaveAnyParentCondition(t *testing.T) {
	t.Run("matching parent conditions", func(t *testing.T) {
		t.Run("matches when any parent has matching condition", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).To(matchers.HaveAnyParentCondition("Accepted", metav1.ConditionTrue))
		})

		t.Run("matches when second parent has matching condition", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).To(matchers.HaveAnyParentCondition("Accepted", metav1.ConditionFalse))
		})

		t.Run("does not match when no parent has matching condition", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).ToNot(matchers.HaveAnyParentCondition("NonExistent", metav1.ConditionTrue))
		})

		t.Run("does not match when status does not match any parent", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).ToNot(matchers.HaveAnyParentCondition("ResolvedRefs", metav1.ConditionUnknown))
		})
	})

	t.Run("matching with reason", func(t *testing.T) {
		t.Run("matches when type, status, and reason all match on any parent", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).To(matchers.HaveAnyParentConditionWithReason("Accepted", metav1.ConditionFalse, "Rejected"))
		})

		t.Run("does not match when reason differs on all parents", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newParentConditions()).ToNot(matchers.HaveAnyParentConditionWithReason("Accepted", metav1.ConditionTrue, "WrongReason"))
		})
	})

	t.Run("empty parents", func(t *testing.T) {
		t.Run("does not match when parents slice is empty", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect([][]metav1.Condition{}).ToNot(matchers.HaveAnyParentCondition("Accepted", metav1.ConditionTrue))
		})
	})
}

func newAncestorConditions() [][]metav1.Condition {
	return [][]metav1.Condition{
		{
			{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "PolicyAccepted"},
		},
	}
}

func TestHaveAnyAncestorCondition(t *testing.T) {
	t.Run("matching ancestor conditions", func(t *testing.T) {
		t.Run("matches when any ancestor has matching condition", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newAncestorConditions()).To(matchers.HaveAnyAncestorCondition("Accepted", metav1.ConditionTrue))
		})

		t.Run("does not match when no ancestor has matching condition", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newAncestorConditions()).ToNot(matchers.HaveAnyAncestorCondition("NonExistent", metav1.ConditionTrue))
		})
	})

	t.Run("matching with reason", func(t *testing.T) {
		t.Run("matches when type, status, and reason all match on any ancestor", func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(newAncestorConditions()).To(matchers.HaveAnyAncestorConditionWithReason("Accepted", metav1.ConditionTrue, "PolicyAccepted"))
		})
	})
}
