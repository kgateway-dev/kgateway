package ir

import "strings"

// ComparePoliciesByCreationTimeAndRef returns the Gateway API conflict ordering for
// two attached policies: older policies win, with a deterministic ref string tie-breaker.
// It ignores PrecedenceWeight, so Gateway API policy kinds such as BackendTLSPolicy, whose
// spec fixes this ordering, use it directly.
func ComparePoliciesByCreationTimeAndRef(a, b PolicyAtt) int {
	if cmp := a.PolicyIr.CreationTime().Compare(b.PolicyIr.CreationTime()); cmp != 0 {
		return cmp
	}
	return strings.Compare(PolicyRefString(a.PolicyRef), PolicyRefString(b.PolicyRef))
}

// WinnerPolicyIndexByCreationTimeAndRef returns the index of the winning policy
// according to ComparePoliciesByCreationTimeAndRef.
func WinnerPolicyIndexByCreationTimeAndRef(policies []PolicyAtt) int {
	winnerIdx := 0
	for i := 1; i < len(policies); i++ {
		if ComparePoliciesByCreationTimeAndRef(policies[i], policies[winnerIdx]) < 0 {
			winnerIdx = i
		}
	}
	return winnerIdx
}

// ComparePolicyPrecedence returns the conflict ordering for two attached kgateway policies
// of the same kind, so the policy that sorts first wins: a higher PrecedenceWeight (set
// with the kgateway.dev/policy-weight annotation) first, then
// ComparePoliciesByCreationTimeAndRef. Policies without the annotation all have weight 0,
// so for them this is the Gateway API ordering.
func ComparePolicyPrecedence(a, b PolicyAtt) int {
	if cmp := comparePolicyWeight(a, b); cmp != 0 {
		return cmp
	}
	return ComparePoliciesByCreationTimeAndRef(a, b)
}

// ComparePolicyWeightAndAge orders two attached policies by PrecedenceWeight (higher
// first), then by creation time (older first). It compares weight regardless of kind and
// returns 0 for a tie, which the caller breaks with a deterministic key.
func ComparePolicyWeightAndAge(a, b PolicyAtt) int {
	if cmp := comparePolicyWeight(a, b); cmp != 0 {
		return cmp
	}
	return a.PolicyIr.CreationTime().Compare(b.PolicyIr.CreationTime())
}

func comparePolicyWeight(a, b PolicyAtt) int {
	switch {
	case a.PrecedenceWeight > b.PrecedenceWeight:
		return -1
	case a.PrecedenceWeight < b.PrecedenceWeight:
		return 1
	default:
		return 0
	}
}

// PolicyRefString returns a deterministic string form of an attached policy ref
// suitable for tie-breaking and hashing.
func PolicyRefString(ref *AttachedPolicyRef) string {
	if ref == nil {
		return ""
	}
	return ref.Group + "/" + ref.Kind + "/" + ref.Namespace + "/" + ref.Name + "/" + ref.SectionName
}
