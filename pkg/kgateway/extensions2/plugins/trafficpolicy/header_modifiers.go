package trafficpolicy

import (
	"fmt"

	header_mutationv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/header_mutation/v3"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/krt"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	headerMutationFilterName = "envoy.extensions.filters.http.header_mutation"
)

// defaultHeaderModifiersFilterStage is where the header mutation filter goes when no policy on the
// chain asks for an earlier placement: after authentication, authorization and rate limiting.
var defaultHeaderModifiersFilterStage = filters.DuringStage(filters.RouteStage)

type headerModifiersIR struct {
	policy *header_mutationv3.HeaderMutationPerRoute
	// filterStage is where this policy asks the chain's header mutation filter to be placed. It is
	// a chain-level property rather than a per-route one, see headerMutationChainEntry.
	filterStage filters.FilterStage[filters.WellKnownFilterStage]
}

var _ PolicySubIR = &headerModifiersIR{}

func (hm *headerModifiersIR) Equals(other PolicySubIR) bool {
	otherheaderModifiers, ok := other.(*headerModifiersIR)
	if !ok {
		return false
	}
	if hm == nil || otherheaderModifiers == nil {
		return hm == nil && otherheaderModifiers == nil
	}

	if hm.filterStage != otherheaderModifiers.filterStage {
		return false
	}
	return proto.Equal(hm.policy, otherheaderModifiers.policy)
}

func (hm *headerModifiersIR) Validate() error {
	if hm == nil || hm.policy == nil {
		return nil
	}

	return hm.policy.Validate()
}

// constructHeaderModifiers constructs the headerModifiers policy IR from the policy specification.
// It resolves any secret-backed header values via the secrets index (ReferenceGrant-enforced).
func constructHeaderModifiers(
	krtctx krt.HandlerContext,
	policy *kgateway.TrafficPolicy,
	from krtcollections.From,
	secrets *krtcollections.SecretIndex,
	out *trafficPolicySpecIr,
) error {
	if policy.Spec.HeaderModifiers == nil {
		return nil
	}

	spec := policy.Spec.HeaderModifiers

	p := &header_mutationv3.HeaderMutationPerRoute{
		Mutations: &header_mutationv3.Mutations{},
	}

	gwReqFilter, err := pluginutils.ConvertHeaderFilter(krtctx, from, secrets, spec.Request)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	reqMutations := pluginutils.ConvertMutations(gwReqFilter)
	p.Mutations.RequestMutations = append(p.Mutations.RequestMutations, reqMutations...)

	gwRespFilter, err := pluginutils.ConvertHeaderFilter(krtctx, from, secrets, spec.Response)
	if err != nil {
		return fmt.Errorf("response: %w", err)
	}
	respMutations := pluginutils.ConvertMutations(gwRespFilter)
	p.Mutations.ResponseMutations = append(p.Mutations.ResponseMutations, respMutations...)

	if len(p.Mutations.RequestMutations) == 0 && len(p.Mutations.ResponseMutations) == 0 {
		p.Mutations = nil
	}

	out.headerModifiers = &headerModifiersIR{
		policy:      p,
		filterStage: convertFilterStageSpec(spec.FilterStage, defaultHeaderModifiersFilterStage),
	}
	return nil
}

// headerMutationChainEntry is the single header mutation filter installed in a filter chain.
//
// Envoy resolves typed_per_filter_config by filter name, and that name-based lookup is what makes
// a route-level policy apply at all. Naming the filter after its stage would break that, so a chain
// gets exactly one header mutation filter under the well-known name and a single stage. When
// policies on the same chain disagree, the earliest requested stage wins, which keeps the output
// independent of the order in which policies are visited.
type headerMutationChainEntry struct {
	filter *header_mutationv3.HeaderMutationPerRoute
	stage  filters.FilterStage[filters.WellKnownFilterStage]
}

// handleHeaderModifiers adds header modifier filters.
func (p *trafficPolicyPluginGwPass) handleHeaderModifiers(fcn string, typedFilterConfig *ir.TypedFilterConfigMap, ir *headerModifiersIR) {
	if ir == nil {
		return
	}

	typedFilterConfig.AddTypedConfig(headerMutationFilterName, ir.policy)

	// Add a filter to the chain. When having a header mutation for a route we need to also have a
	// empty header mutation filter in the chain, otherwise it will be ignored.
	// If there is also header mutation filter for the listener, it will not override this one.
	if p.headerMutationInChain == nil {
		p.headerMutationInChain = make(map[string]*headerMutationChainEntry)
	}

	entry, ok := p.headerMutationInChain[fcn]
	if !ok {
		p.headerMutationInChain[fcn] = &headerMutationChainEntry{
			filter: &header_mutationv3.HeaderMutationPerRoute{},
			stage:  ir.filterStage,
		}
		return
	}
	if filters.FilterStageComparison(ir.filterStage, entry.stage) < 0 {
		entry.stage = ir.filterStage
	}
}
