package ir

import "strings"

// ComparePolicyPrecedence returns the conflict ordering for two attached policies of the
// same kind, so the policy that sorts first wins. A higher PrecedenceWeight (set with the
// kgateway.dev/policy-weight annotation) sorts first. Between equal weights, the older
// policy sorts first, as Gateway API requires, and the policy ref string breaks the
// remaining ties deterministically. Policies without the annotation all have weight 0, so
// for them this is the Gateway API ordering.
func ComparePolicyPrecedence(a, b PolicyAtt) int {
	if a.PrecedenceWeight != b.PrecedenceWeight {
		if a.PrecedenceWeight > b.PrecedenceWeight {
			return -1
		}
		return 1
	}
	if cmp := a.PolicyIr.CreationTime().Compare(b.PolicyIr.CreationTime()); cmp != 0 {
		return cmp
	}
	return strings.Compare(PolicyRefString(a.PolicyRef), PolicyRefString(b.PolicyRef))
}

// WinnerPolicyIndex returns the index of the winning policy according to
// ComparePolicyPrecedence.
func WinnerPolicyIndex(policies []PolicyAtt) int {
	winnerIdx := 0
	for i := 1; i < len(policies); i++ {
		if ComparePolicyPrecedence(policies[i], policies[winnerIdx]) < 0 {
			winnerIdx = i
		}
	}
	return winnerIdx
}

// PolicyRefString returns a deterministic string form of an attached policy ref
// suitable for tie-breaking and hashing.
func PolicyRefString(ref *AttachedPolicyRef) string {
	if ref == nil {
		return ""
	}
	return ref.Group + "/" + ref.Kind + "/" + ref.Namespace + "/" + ref.Name + "/" + ref.SectionName
}
