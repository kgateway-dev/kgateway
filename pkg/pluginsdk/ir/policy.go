package ir

import "strings"

// ComparePolicyPrecedence returns the conflict ordering for two attached policies of the
// same kind, so the policy that sorts first wins: ComparePolicyWeightAndAge, then the
// PolicyRefString of the ref to break the remaining ties deterministically. Policies
// without the kgateway.dev/policy-weight annotation all have weight 0, so for them this is
// the Gateway API ordering.
func ComparePolicyPrecedence(a, b PolicyAtt) int {
	if cmp := ComparePolicyWeightAndAge(a, b); cmp != 0 {
		return cmp
	}
	return strings.Compare(PolicyRefString(a.PolicyRef), PolicyRefString(b.PolicyRef))
}

// ComparePolicyWeightAndAge orders two attached policies by PrecedenceWeight (set with the
// kgateway.dev/policy-weight annotation, higher first), then by creation time (older first,
// as Gateway API requires). It compares weight regardless of kind and returns 0 for a tie,
// which the caller breaks with a deterministic key.
func ComparePolicyWeightAndAge(a, b PolicyAtt) int {
	if a.PrecedenceWeight != b.PrecedenceWeight {
		if a.PrecedenceWeight > b.PrecedenceWeight {
			return -1
		}
		return 1
	}
	return a.PolicyIr.CreationTime().Compare(b.PolicyIr.CreationTime())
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
