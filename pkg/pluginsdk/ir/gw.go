package ir

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unique"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
)

const delimiter = "/"

var VirtualBuiltInGK = schema.GroupKind{
	Group: "builtin",
	Kind:  "builtin",
}

type BackendInit struct {
	// InitEnvoyBackend optionally returns an `*ir.EndpointsForBackend` that can be used
	// to initialize a ClusterLoadAssignment inline on the Cluster, with proper locality
	// based prioritization applied, as well as endpoint plugins applied.
	// This will never override a ClusterLoadAssignment that is set inside of an InitEnvoyBackend implementation.
	// The CLA is only added if the Cluster has a compatible type (EDS, LOGICAL_DNS, STRICT_DNS).
	InitEnvoyBackend func(ctx context.Context, in BackendObjectIR, out *envoyclusterv3.Cluster) *EndpointsForBackend
}

type PolicyRef struct {
	Group       string
	Kind        string
	Name        string
	SectionName string
	MatchLabels map[string]string
}

type AttachedPolicyRef struct {
	Group string
	Kind  string
	Name  string
	// policies are local namespace only, but we need this here for usage when
	// processing attached policy reports
	Namespace   string
	SectionName string
}

func (ref *AttachedPolicyRef) ID() string {
	// The ID is retained for every route a policy attaches to (e.g. in MergeOrigins),
	// so intern it to share a single backing string across all copies.
	return unique.Make(ref.Group + delimiter + ref.Kind + delimiter + ref.Namespace + delimiter + ref.Name).Value()
}

// IDWithSectionName returns ID() with SectionName appended when set.
func (ref *AttachedPolicyRef) IDWithSectionName() string {
	id := ref.ID()
	if ref.SectionName != "" {
		id += delimiter + ref.SectionName
	}
	return id
}

type PolicyAtt struct {
	// GroupKind is the GK of the original policy object
	GroupKind schema.GroupKind

	// Generation of the Policy CR contributing to this attachment
	Generation int64

	// original object. ideally with structural errors removed.
	// Opaque to us other than metadata.
	PolicyIr PolicyIR

	// PolicyRef is a ref to the original policy that is attached (can be used to report status correctly).
	// nil if the attachment was done via extension ref or if PolicyAtt is the result of MergePolicies(...)
	PolicyRef *AttachedPolicyRef

	// InheritedPolicyPriority is the priority of the policy when it is inherited by a child resource
	// of the resource this policy is attached to
	InheritedPolicyPriority apiannotations.InheritedPolicyPriorityValue

	// Errors should be formatted for users, so do not include internal lib errors.
	// Instead use a well defined error such as ErrInvalidConfig
	Errors []error

	// HierarchicalPriority is the priority of the policy in an inheritance hierarchy.
	// A higher value means higher priority. It is used to accurately merge policies
	// that are at different levels in the config tree hierarchy.
	HierarchicalPriority int

	// PrecedenceWeight specifies the weight of the policy as an integer value (negative values are allowed).
	// Policies with higher weight implies higher priority, and are evaluated before policies with lower weight.
	// By default, policies have a weight of 0.
	// The policy's weight is relevant to policy prioritization during policy merging, such that higher priority
	// policies are preferred during a merge conflict or when ordering policies during a merge.
	PrecedenceWeight int32

	// MergeOrigins maps field names in the PolicyIr to their original source in the merged PolicyAtt.
	// It can be used to determine which PolicyAtt a merged field came from.
	// Only relevant to policy merging and does not contribute to KRT events
	// +noKrtEquals
	MergeOrigins MergeOrigins
}

// ComparePolicyAtts orders policies attached to one target from highest to lowest priority:
// by PrecedenceWeight for the same kind if the weights are different, then by creation time.
func ComparePolicyAtts(a, b PolicyAtt) int {
	if a.GroupKind == b.GroupKind {
		if a.PrecedenceWeight > b.PrecedenceWeight {
			return -1
		} else if a.PrecedenceWeight < b.PrecedenceWeight {
			return 1
		}
	}
	if c := a.PolicyIr.CreationTime().Compare(b.PolicyIr.CreationTime()); c != 0 {
		return c
	}
	// Kubernetes creationTimestamp only has second granularity, so policies applied
	// together (e.g. via a single `kubectl apply`) routinely tie on weight and creation
	// time. Without a final deterministic tiebreaker the order would depend on upstream
	// map iteration, which is randomized per process and produces nondeterministic merge
	// results across control-plane restarts. Break ties on the policy identity.
	return strings.Compare(policyAttSortKey(a), policyAttSortKey(b))
}

// policyAttSortKey returns a stable identity key for a PolicyAtt, used as the final
// tiebreaker when ordering policies that are otherwise equal (same weight and creation time).
func policyAttSortKey(a PolicyAtt) string {
	if a.PolicyRef != nil {
		return a.PolicyRef.IDWithSectionName()
	}
	return a.GroupKind.String()
}

func (c PolicyAtt) FormatErrors() string {
	errs := make([]string, len(c.Errors))
	for i, err := range c.Errors {
		errs[i] = err.Error()
	}
	return strings.Join(errs, "; ")
}

type PolicyAttachmentOpts func(*PolicyAtt)

func WithInheritedPolicyPriority(priority apiannotations.InheritedPolicyPriorityValue) PolicyAttachmentOpts {
	return func(p *PolicyAtt) {
		p.InheritedPolicyPriority = priority
	}
}

func (c PolicyAtt) Obj() PolicyIR {
	return c.PolicyIr
}

func (c PolicyAtt) TargetRef() *AttachedPolicyRef {
	return c.PolicyRef
}

func (c PolicyAtt) Equals(in PolicyAtt) bool {
	if !slices.EqualFunc(c.Errors, in.Errors, func(e1, e2 error) bool {
		if e1 == nil && e2 != nil {
			return false
		}
		if e1 != nil && e2 == nil {
			return false
		}
		if (e1 != nil && e2 != nil) && e1.Error() != e2.Error() {
			return false
		}

		return true
	}) {
		return false
	}

	return c.GroupKind == in.GroupKind &&
		c.Generation == in.Generation &&
		c.PolicyIr.Equals(in.PolicyIr) &&
		ptrEquals(c.PolicyRef, in.PolicyRef) &&
		c.InheritedPolicyPriority == in.InheritedPolicyPriority &&
		c.HierarchicalPriority == in.HierarchicalPriority &&
		c.PrecedenceWeight == in.PrecedenceWeight
}

func ptrEquals[T comparable](a, b *T) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

type AttachedPolicies struct {
	Policies map[schema.GroupKind][]PolicyAtt
}

// ApplyOrderedGroupKinds returns a list of GroupKinds sorted by their application order
// from highest to lowest priority.
// Built-in policies are applied first as they are of highest priority relative to other GroupKinds
// as they are considered more specific than other policy attachments.
func (a AttachedPolicies) ApplyOrderedGroupKinds() []schema.GroupKind {
	return slices.SortedStableFunc(maps.Keys(a.Policies), func(a, b schema.GroupKind) int {
		switch {
		case a.Group == VirtualBuiltInGK.Group:
			// If a is builtin, a should come before b
			return -1
		case b.Group == VirtualBuiltInGK.Group:
			// If b is builtin, a should come after b
			return 1
		default:
			// neither is builtin, preserve relative order
			return 0
		}
	})
}

func (a AttachedPolicies) Equals(b AttachedPolicies) bool {
	if len(a.Policies) != len(b.Policies) {
		return false
	}
	for k, v := range a.Policies {
		v2 := b.Policies[k]
		if len(v) != len(v2) {
			return false
		}
		for i, v := range v {
			if !v.Equals(v2[i]) {
				return false
			}
		}
	}
	return true
}

// Append appends the policies in l in the given order to the policies in a.
func (a *AttachedPolicies) Append(l ...AttachedPolicies) {
	for _, l := range l {
		for k, v := range l.Policies {
			if a.Policies == nil {
				a.Policies = make(map[schema.GroupKind][]PolicyAtt)
			}
			a.Policies[k] = append(a.Policies[k], v...)
		}
	}
}

// Append appends the policies in l in the given order to the policies in a.
func (a *AttachedPolicies) AppendWithPriority(HierarchicalPriority int, l ...AttachedPolicies) {
	for _, l := range l {
		for k, v := range l.Policies {
			if a.Policies == nil {
				a.Policies = make(map[schema.GroupKind][]PolicyAtt)
			}
			// Copy before mutating: v aliases the source AttachedPolicies, which is
			// KRT collection output shared across translations (e.g. a delegating parent
			// route shared by all its delegatee children). Mutating it in place corrupts
			// that shared state and races with other consumers.
			cp := make([]PolicyAtt, len(v))
			copy(cp, v)
			for j := range cp {
				cp[j].HierarchicalPriority = HierarchicalPriority
			}
			a.Policies[k] = append(a.Policies[k], cp...)
		}
	}
}

// Prepend prepends the policies in l in the given to the policies in a.
func (a *AttachedPolicies) Prepend(hierarchicalPriority int, l ...AttachedPolicies) {
	// iterate in the reverse order so that the input order in l is preserved at the end
	for _, src := range slices.Backward(l) {
		for k, v := range src.Policies {
			if a.Policies == nil {
				a.Policies = make(map[schema.GroupKind][]PolicyAtt)
			}
			// Copy before mutating: see AppendWithPriority. v also backs the result, so
			// without a copy the append below could write into the shared source's array.
			cp := make([]PolicyAtt, len(v))
			copy(cp, v)
			for j := range cp {
				cp[j].HierarchicalPriority = hierarchicalPriority
			}
			a.Policies[k] = append(cp, a.Policies[k]...)
		}
	}
}

func (l AttachedPolicies) MarshalJSON() ([]byte, error) {
	m := map[string][]PolicyAtt{}
	for k, v := range l.Policies {
		m[k.String()] = v
	}

	return json.Marshal(m)
}

type HttpRouteRuleIR struct {
	ExtensionRefs    AttachedPolicies
	AttachedPolicies AttachedPolicies
	Backends         []HttpBackendOrDelegate
	Matches          []gwv1.HTTPRouteMatch
	Name             string

	// Err contains any error encountered during the construction of this HttpRouteRuleIR
	// that should be propagated through to translation to any derived ir.HttpRouteRuleMatchIRs
	Err error
}

type HttpBackendOrDelegate struct {
	AttachedPolicies AttachedPolicies
	Backend          *BackendRefIR
	Delegate         *ObjectSource

	// FiltersErr contains any error resolving the backendRef's filters (e.g. an ExtensionRef
	// to a missing policy), so that translation fails closed for this backend.
	FiltersErr error
}

func (h HttpBackendOrDelegate) Equals(other HttpBackendOrDelegate) bool {
	if !h.AttachedPolicies.Equals(other.AttachedPolicies) {
		return false
	}
	if !errorsEqual(h.FiltersErr, other.FiltersErr) {
		return false
	}
	if h.Backend != nil && other.Backend != nil {
		return h.Backend.Equals(*other.Backend)
	}
	if h.Backend == nil && other.Backend == nil {
		if h.Delegate == nil && other.Delegate == nil {
			return true
		}
		if h.Delegate != nil && other.Delegate != nil {
			return h.Delegate.Equals(*other.Delegate)
		}
		return false
	}
	return false
}
