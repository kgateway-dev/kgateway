package trafficpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	mutation_rulesv3 "github.com/envoyproxy/go-control-plane/envoy/config/common/mutation_rules/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extensiondynamicmodulev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/dynamic_modules/v3"
	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	dynamicmodulesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/dynamic_modules/v3"
	header_mutationv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/header_mutation/v3"
	envoytypematcher "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/policy"
)

type mergeOpts struct {
	TrafficPolicy TrafficPolicyMergeOpts `json:"trafficPolicy"`
}

type TrafficPolicyMergeOpts struct {
	ExtAuth string `json:"extAuth,omitempty"`

	ExtProc string `json:"extProc,omitempty"`

	Transformation string `json:"transformation,omitempty"`

	ACL string `json:"acl,omitempty"`
}

// Merge shallow-merges other into o: o's already-set fields win, other only
// fills fields o left empty.
func (o TrafficPolicyMergeOpts) Merge(other TrafficPolicyMergeOpts) TrafficPolicyMergeOpts {
	merged := o

	if merged.ExtAuth == "" {
		merged.ExtAuth = other.ExtAuth
	}
	if merged.ExtProc == "" {
		merged.ExtProc = other.ExtProc
	}
	if merged.Transformation == "" {
		merged.Transformation = other.Transformation
	}
	if merged.ACL == "" {
		merged.ACL = other.ACL
	}

	return merged
}

// A deep-merge branch must never write through p1's sub-IR pointer.
//
// p1 is a fresh accumulator, but its sub-IRs are not: a shallow merge sets them to
// p2's sub-IR verbatim (see defaultMerge), and p2's IR is KRT collection output shared
// across every translation that references the policy. Because merging is always a
// shallow merge within a hierarchy followed by a deep merge across hierarchies
// (see policy.GetMergeStrategy and policy.MergePolicies), any deep-merge branch that
// mutates p1's sub-IR in place writes the merged result into the source policy. That
// policy then contributes its already-merged value to the next translation, so config
// accumulates across routes and across translation cycles.
//
// The two helpers below make the write land on a private copy instead.

// copyForMerge returns a shallow copy of in that is safe for a deep-merge branch to
// mutate, or a new zero value if in is nil. Callers must replace whole fields rather
// than mutating through the slices, maps and pointers the copy still shares with in.
func copyForMerge[T any](in *T) *T {
	if in == nil {
		var zero T
		return &zero
	}
	cp := *in
	return &cp
}

// providerConfig is a per-provider config of a merged sub-IR (extAuth, extProc) that
// records which policies it came from, so that a merge that drops some of a field's
// configs can tell which policies still contribute to the field.
type providerConfig[T any] interface {
	getMergeOrigins() sets.Set[string]
	withMergeOrigins(sets.Set[string]) T
}

// fieldMergeOrigins returns the policies that contribute field of p2: p2Ref if set,
// otherwise p2's own merge origins for field.
func fieldMergeOrigins(field string, p2Ref *ir.AttachedPolicyRef, p2MergeOrigins ir.MergeOrigins) sets.Set[string] {
	if p2Ref != nil {
		return sets.New(p2Ref.ID())
	}
	return p2MergeOrigins[field].Clone()
}

// withMergeOrigins returns a new slice of cfgs in which each config that has no merge
// origins yet is replaced by a copy attributed to origins. A config without merge
// origins has not been through a merge that combined configs, so all of the field's
// origins are its own. The configs in cfgs are never modified.
func withMergeOrigins[T providerConfig[T]](cfgs []T, origins sets.Set[string]) []T {
	out := make([]T, len(cfgs))
	for i, cfg := range cfgs {
		if cfg.getMergeOrigins() == nil {
			cfg = cfg.withMergeOrigins(origins.Clone())
		}
		out[i] = cfg
	}
	return out
}

// unionMergeOrigins returns the policies that contribute to cfgs.
func unionMergeOrigins[T providerConfig[T]](cfgs []T) sets.Set[string] {
	out := sets.New[string]()
	for _, cfg := range cfgs {
		out = out.Union(cfg.getMergeOrigins())
	}
	return out
}

// copyWithFilterConfig returns a copy of cfg carrying filterConfig, for the dynamic
// module sub-IRs (transformation, httpACL) whose merged output is a rewritten
// FilterConfig on an otherwise identical per-route config.
func copyWithFilterConfig(
	cfg *dynamicmodulesv3.DynamicModuleFilterPerRoute,
	filterConfig *anypb.Any,
) *dynamicmodulesv3.DynamicModuleFilterPerRoute {
	out, _ := proto.Clone(cfg).(*dynamicmodulesv3.DynamicModuleFilterPerRoute)
	if out == nil {
		out = &dynamicmodulesv3.DynamicModuleFilterPerRoute{}
	}
	out.FilterConfig = filterConfig
	return out
}

// MergeTrafficPolicies merges two TrafficPolicy IRs, returning a map that contains information
// about the origin policy reference for each merged field.
func MergeTrafficPolicies(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	tpOpts TrafficPolicyMergeOpts,
) {
	if p1 == nil || p2 == nil {
		return
	}

	// Buffering and HTTP upgrades are individually merged with the same
	// precedence rules as every other field. Capture the fields that belonged to
	// p1 so their mutual exclusion can be resolved once, after all field merges.
	// MergePolicies folds valid policies from left to right, and the resolver
	// restores the invariant after every fold: a merged policy never contains
	// both an enabled buffer and an HTTP upgrade.
	p1HadBuffer := bufferEnabled(p1.spec.buffer)
	p1HadHTTPUpgrade := p1.spec.httpUpgrade != nil

	mergeFuncs := []func(*TrafficPolicy, *TrafficPolicy, *ir.AttachedPolicyRef, ir.MergeOrigins, policy.MergeOptions, ir.MergeOrigins, TrafficPolicyMergeOpts){
		mergeExtProc,
		mergeRustformation,
		mergeExtAuth,
		mergeLocalRateLimit,
		mergeGlobalRateLimit,
		mergeCORS,
		mergeCSRF,
		mergeHeaderModifiers,
		mergeRequestMirror,
		mergeBuffer,
		mergeAutoHostRewrite,
		mergeTimeouts,
		mergeRetry,
		mergeInternalRedirect,
		mergeRBAC,
		mergeJwt,
		mergeCompression,
		mergeBasicAuth,
		mergeURLRewrite,
		mergeAPIKeyAuth,
		mergeOAuth,
		mergeRouteTracing,
		mergeFaultInjection,
		mergeHttpACL,
		mergeStatPrefix,
		mergeHTTPUpgrade,
		mergeGRPCWeb,
	}

	for _, mergeFunc := range mergeFuncs {
		mergeFunc(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, tpOpts)
	}

	resolveBufferHTTPUpgradeConflict(p1, p2, opts, mergeOrigins, p1HadBuffer, p1HadHTTPUpgrade)
}

func mergeTrafficPolicies(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	mergeSettingsJSON string,
) {
	var polMergeOpts mergeOpts
	if mergeSettingsJSON != "" {
		err := json.Unmarshal([]byte(mergeSettingsJSON), &polMergeOpts)
		if err != nil {
			logger.Error("error parsing merge settings; skipping merge", "value", mergeSettingsJSON, "error", err)
			return
		}
	}

	MergeTrafficPolicies(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, polMergeOpts.TrafficPolicy)
}

func mergeExtProc(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	tpOpts TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[extprocIR]{
		Get: func(spec *trafficPolicySpecIr) *extprocIR { return spec.extProc },
		Set: func(spec *trafficPolicySpecIr, val *extprocIR) { spec.extProc = val },
	}

	if tpOpts.ExtProc != "" {
		// this is merging 2 policies at the same hierarchical level (no parent->child relationship),
		// so use mergeOpts since it overrides the default merge strategy
		opts.Strategy = policy.ToInternalMergeStrategy(tpOpts.ExtProc)
	}
	if !policy.IsMergeable(p1.spec.extProc, p2.spec.extProc, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedDeepMerge:
		p1.spec.extProc = copyForMerge(p1.spec.extProc)
		// p2 will always have just 1 item in its providerNames, and if p1 contains that then
		// it implies that this provider was already considered from a higher priority policy,
		// so ignore it
		if p2.spec.extProc.providerNames.Len() > 0 && !p1.spec.extProc.providerNames.IsSuperset(p2.spec.extProc.providerNames) {
			// Always Concat so that the original slice in the IR is never modified
			// Note: p1 is preferred over p2 (slice order)
			p1.spec.extProc.perProviderConfig = slices.Concat(
				withMergeOrigins(p1.spec.extProc.perProviderConfig, mergeOrigins["extProc"]),
				withMergeOrigins(p2.spec.extProc.perProviderConfig, fieldMergeOrigins("extProc", p2Ref, p2MergeOrigins)),
			)
			// Always Clone so that the original slice in the IR is never modified
			tmp := p1.spec.extProc.providerNames.Clone()
			tmp.Insert(p2.spec.extProc.providerNames.UnsortedList()...)
			p1.spec.extProc.providerNames = tmp
			mergeOrigins.Append("extProc", p2Ref, p2MergeOrigins)
		}
		if p2.spec.extProc.disableAllProviders {
			p1.spec.extProc.disableAllProviders = true
			mergeOrigins.SetOne("extProc", p2Ref, p2MergeOrigins)
		}

	case policy.OverridableDeepMerge:
		// Disabling all providers conflicts with enabling any of them, so there is nothing
		// to deep merge: p2 is preferred over p1
		if p1.spec.extProc != nil && p1.spec.extProc.disableAllProviders != p2.spec.extProc.disableAllProviders {
			opts.Strategy = policy.OverridableShallowMerge
			defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "extProc")
			return
		}
		p1.spec.extProc = copyForMerge(p1.spec.extProc)
		if p2.spec.extProc.providerNames.Len() > 0 {
			// p2 is preferred over p1, so if both configure the same provider then p2's config
			// replaces p1's. withMergeOrigins always returns a new slice, so the original
			// slice in the IR is never modified
			p1Only := slices.DeleteFunc(withMergeOrigins(p1.spec.extProc.perProviderConfig, mergeOrigins["extProc"]), func(cfg *perProviderExtProcConfig) bool {
				return p2.spec.extProc.providerNames.Has(providerName(cfg.provider))
			})
			// Note: p2 is preferred over p1 (slice order)
			p1.spec.extProc.perProviderConfig = slices.Concat(
				withMergeOrigins(p2.spec.extProc.perProviderConfig, fieldMergeOrigins("extProc", p2Ref, p2MergeOrigins)),
				p1Only,
			)
			// Always Clone so that the original slice in the IR is never modified
			tmp := p1.spec.extProc.providerNames.Clone()
			tmp.Insert(p2.spec.extProc.providerNames.UnsortedList()...)
			p1.spec.extProc.providerNames = tmp
			// A policy whose provider config p2 replaced no longer contributes to the field
			mergeOrigins["extProc"] = unionMergeOrigins(p1.spec.extProc.perProviderConfig)
		}
		if p2.spec.extProc.disableAllProviders {
			p1.spec.extProc.disableAllProviders = true
			mergeOrigins.SetOne("extProc", p2Ref, p2MergeOrigins)
		}

	default:
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "extProc")
	}
}

func mergeRustFormationActionListJson(action string, obj1, obj2 map[string]any) {
	list1, ok1 := obj1[action].([]any)
	list2, ok2 := obj2[action].([]any)
	if !ok1 {
		if ok2 {
			obj1[action] = list2
		}
	} else if ok2 {
		obj1[action] = append(list1, list2...)
	}
}

func mergeRustFormationActionBody(obj1, obj2 map[string]any) {
	body2, ok := obj2["body"]
	if ok {
		obj1["body"] = body2
	}
}

func mergeRustFormationRequestResponseJson(field string, m1, m2 map[string]any) {
	obj1, ok1 := m1[field].(map[string]any)
	obj2, ok2 := m2[field].(map[string]any)
	if !ok1 {
		if ok2 {
			m1[field] = m2[field]
		}
	} else if ok2 {
		mergeRustFormationActionListJson("add", obj1, obj2)
		mergeRustFormationActionListJson("remove", obj1, obj2)
		mergeRustFormationActionListJson("set", obj1, obj2)

		mergeRustFormationActionBody(obj1, obj2)
	}
}

func mergeRustformationJsonInPlace(obj1, obj2 any) error {
	m1, ok1 := obj1.(map[string]any)
	m2, ok2 := obj2.(map[string]any)
	if !ok1 || !ok2 {
		return errors.New("both arguments must be map[string]any")
	}

	mergeRustFormationRequestResponseJson("response", m1, m2)
	mergeRustFormationRequestResponseJson("request", m1, m2)

	return nil
}

func mergeRustformation(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	tpOpts TrafficPolicyMergeOpts,
) {
	if tpOpts.Transformation != "" {
		// this is merging 2 policies at the same hierarchical level (no parent->child relationship),
		// so use tpOpts since it overrides the default merge strategy
		opts.Strategy = policy.ToInternalMergeStrategy(tpOpts.Transformation)
	}

	if !policy.IsMergeable(p1.spec.rustformation, p2.spec.rustformation, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedShallowMerge, policy.OverridableShallowMerge:
		accessor := fieldAccessor[rustformationIR]{
			Get: func(spec *trafficPolicySpecIr) *rustformationIR { return spec.rustformation },
			Set: func(spec *trafficPolicySpecIr, val *rustformationIR) { spec.rustformation = val },
		}
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "transformation")

	case policy.AugmentedDeepMerge, policy.OverridableDeepMerge:
		if p1.spec.rustformation == nil {
			filterCfg, _ := utils.MessageToAny(&wrapperspb.StringValue{
				Value: "{}",
			})
			p1.spec.rustformation = &rustformationIR{config: &dynamicmodulesv3.DynamicModuleFilterPerRoute{
				DynamicModuleConfig: &extensiondynamicmodulev3.DynamicModuleConfig{
					Name: RustformationModuleName,
				},
				FilterName:         RustformationFilterName,
				PerRouteConfigName: RustformationFilterName, //nolint:staticcheck // SA1019: PerRouteConfigName is kept for legacy migration purposes
				FilterConfig:       filterCfg,
			}}
		}
		p1Json, err := utils.AnyToJson(p1.spec.rustformation.config.FilterConfig)
		if err != nil {
			logger.Error("failed to convert p1 config to json", "error", err.Error())
			return
		}
		p2Json, err := utils.AnyToJson(p2.spec.rustformation.config.FilterConfig)
		if err != nil {
			logger.Error("failed to convert p2 config to json", "error", err.Error())
			return
		}

		var anyMsg *anypb.Any
		if p1Json == nil {
			anyMsg, err = utils.JsonToAny(p2Json)
		} else if p2Json == nil {
			return
		} else {
			if opts.Strategy == policy.OverridableDeepMerge {
				err = mergeRustformationJsonInPlace(p1Json, p2Json)
				if err != nil {
					logger.Error("failed to merge json", "error", err.Error())
					return
				}
				anyMsg, err = utils.JsonToAny(p1Json)
			} else {
				err = mergeRustformationJsonInPlace(p2Json, p1Json)
				if err != nil {
					logger.Error("failed to merge json", "error", err.Error())
					return
				}
				anyMsg, err = utils.JsonToAny(p2Json)
			}
		}

		if err != nil {
			logger.Error("failed to convert json to any", "error", err.Error())
			return
		}

		p1.spec.rustformation = &rustformationIR{
			config: copyWithFilterConfig(p1.spec.rustformation.config, anyMsg),
		}
		mergeOrigins.Append("transformation", p2Ref, p2MergeOrigins)

	default:
		logger.Warn("unsupported merge strategy for transformation policy", "strategy", opts.Strategy, "policy", p2Ref)
	}
}

func mergeExtAuth(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	tpOpts TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[extAuthIR]{
		Get: func(spec *trafficPolicySpecIr) *extAuthIR { return spec.extAuth },
		Set: func(spec *trafficPolicySpecIr, val *extAuthIR) { spec.extAuth = val },
	}

	if tpOpts.ExtAuth != "" {
		// this is merging 2 policies at the same hierarchical level (no parent->child relationship),
		// so use mergeOpts since it overrides the default merge strategy
		opts.Strategy = policy.ToInternalMergeStrategy(tpOpts.ExtAuth)
	}
	if !policy.IsMergeable(p1.spec.extAuth, p2.spec.extAuth, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedDeepMerge:
		p1.spec.extAuth = copyForMerge(p1.spec.extAuth)
		// as p2 is not a merged policy, it will always have just 1 item in its providerNames
		// as each extauth policy can only reference a single provider.
		// If p1 contains the singular provider in p2 then it implies that this provider
		// was already considered from a higher priority policy, so ignore it
		if p2.spec.extAuth.providerNames.Len() > 0 && !p1.spec.extAuth.providerNames.IsSuperset(p2.spec.extAuth.providerNames) {
			// Always Concat so that the original slice in the IR is never modified
			// Note: p1 is preferred over p2 (slice order)
			p1.spec.extAuth.perProviderConfig = slices.Concat(
				withMergeOrigins(p1.spec.extAuth.perProviderConfig, mergeOrigins["extAuth"]),
				withMergeOrigins(p2.spec.extAuth.perProviderConfig, fieldMergeOrigins("extAuth", p2Ref, p2MergeOrigins)),
			)
			// Always Clone so that the original slice in the IR is never modified
			tmp := p1.spec.extAuth.providerNames.Clone()
			tmp.Insert(p2.spec.extAuth.providerNames.UnsortedList()...)
			p1.spec.extAuth.providerNames = tmp
			mergeOrigins.Append("extAuth", p2Ref, p2MergeOrigins)
		}
		if p2.spec.extAuth.disableAllProviders {
			p1.spec.extAuth.disableAllProviders = true
			mergeOrigins.SetOne("extAuth", p2Ref, p2MergeOrigins)
		}

	case policy.OverridableDeepMerge:
		// Disabling all providers conflicts with enabling any of them, so there is nothing
		// to deep merge: p2 is preferred over p1
		if p1.spec.extAuth != nil && p1.spec.extAuth.disableAllProviders != p2.spec.extAuth.disableAllProviders {
			opts.Strategy = policy.OverridableShallowMerge
			defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "extAuth")
			return
		}
		p1.spec.extAuth = copyForMerge(p1.spec.extAuth)
		if p2.spec.extAuth.providerNames.Len() > 0 {
			// p2 is preferred over p1, so if both configure the same provider then p2's config
			// replaces p1's. withMergeOrigins always returns a new slice, so the original
			// slice in the IR is never modified
			p1Only := slices.DeleteFunc(withMergeOrigins(p1.spec.extAuth.perProviderConfig, mergeOrigins["extAuth"]), func(cfg *perProviderExtAuthConfig) bool {
				return p2.spec.extAuth.providerNames.Has(providerName(cfg.provider))
			})
			// Note: p2 is preferred over p1 (slice order)
			p1.spec.extAuth.perProviderConfig = slices.Concat(
				withMergeOrigins(p2.spec.extAuth.perProviderConfig, fieldMergeOrigins("extAuth", p2Ref, p2MergeOrigins)),
				p1Only,
			)
			// Always Clone so that the original slice in the IR is never modified
			tmp := p1.spec.extAuth.providerNames.Clone()
			tmp.Insert(p2.spec.extAuth.providerNames.UnsortedList()...)
			p1.spec.extAuth.providerNames = tmp
			// A policy whose provider config p2 replaced no longer contributes to the field
			mergeOrigins["extAuth"] = unionMergeOrigins(p1.spec.extAuth.perProviderConfig)
		}
		if p2.spec.extAuth.disableAllProviders {
			p1.spec.extAuth.disableAllProviders = true
			mergeOrigins.SetOne("extAuth", p2Ref, p2MergeOrigins)
		}

	default:
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "extAuth")
	}
}

func mergeJwt(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[jwtIr]{
		Get: func(spec *trafficPolicySpecIr) *jwtIr { return spec.jwt },
		Set: func(spec *trafficPolicySpecIr, val *jwtIr) { spec.jwt = val },
	}

	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "jwt")
}

func mergeCompression(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	{
		accessor := fieldAccessor[compressionIR]{
			Get: func(spec *trafficPolicySpecIr) *compressionIR { return spec.compression },
			Set: func(spec *trafficPolicySpecIr, val *compressionIR) { spec.compression = val },
		}

		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "compression")
	}
	{
		accessor := fieldAccessor[decompressionIR]{
			Get: func(spec *trafficPolicySpecIr) *decompressionIR { return spec.decompression },
			Set: func(spec *trafficPolicySpecIr, val *decompressionIR) { spec.decompression = val },
		}

		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "decompression")
	}
}

func mergeOAuth(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[oauthIR]{
		Get: func(spec *trafficPolicySpecIr) *oauthIR { return spec.oauth2 },
		Set: func(spec *trafficPolicySpecIr, val *oauthIR) { spec.oauth2 = val },
	}

	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "oidc")
}

func mergeLocalRateLimit(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[localRateLimitIR]{
		Get: func(spec *trafficPolicySpecIr) *localRateLimitIR { return spec.localRateLimit },
		Set: func(spec *trafficPolicySpecIr, val *localRateLimitIR) { spec.localRateLimit = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "rateLimit.local")
}

func mergeGlobalRateLimit(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[globalRateLimitIR]{
		Get: func(spec *trafficPolicySpecIr) *globalRateLimitIR { return spec.globalRateLimit },
		Set: func(spec *trafficPolicySpecIr, val *globalRateLimitIR) { spec.globalRateLimit = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "rateLimit.global")
}

func mergeCORS(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[corsIR]{
		Get: func(spec *trafficPolicySpecIr) *corsIR { return spec.cors },
		Set: func(spec *trafficPolicySpecIr, val *corsIR) { spec.cors = val },
	}
	if !policy.IsMergeable(p1.spec.cors, p2.spec.cors, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedDeepMerge, policy.OverridableDeepMerge:
		// If either policy disables CORS, disabling conflicts with enabling so fall back to shallow semantics.
		if isCorsDisabled(p1.spec.cors) || isCorsDisabled(p2.spec.cors) {
			if opts.Strategy == policy.OverridableDeepMerge {
				opts.Strategy = policy.OverridableShallowMerge
				defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "cors")
			}
			return
		}
		var merged *corsv3.CorsPolicy
		if opts.Strategy == policy.AugmentedDeepMerge {
			merged = deepMergeCorsPolicy(p1.spec.cors.policy, p2.spec.cors.policy)
		} else {
			merged = deepMergeCorsPolicy(p2.spec.cors.policy, p1.spec.cors.policy)
		}
		p1.spec.cors = &corsIR{policy: merged}
		mergeOrigins.Append("cors", p2Ref, p2MergeOrigins)

	default:
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "cors")
	}
}

func isCorsDisabled(c *corsIR) bool {
	if c == nil || c.policy == nil {
		return false
	}
	fe := c.policy.GetFilterEnabled()
	return fe != nil && fe.GetDefaultValue().GetNumerator() == 0
}

// deepMergeCorsPolicy returns a new CorsPolicy with fields from preferred taking
// precedence over fallback. Neither input policy is mutated.
func deepMergeCorsPolicy(preferred, fallback *corsv3.CorsPolicy) *corsv3.CorsPolicy {
	if preferred == nil {
		return proto.Clone(fallback).(*corsv3.CorsPolicy)
	}
	out := proto.Clone(preferred).(*corsv3.CorsPolicy)
	if fallback == nil {
		return out
	}

	for _, m := range fallback.GetAllowOriginStringMatch() {
		if !slices.ContainsFunc(out.GetAllowOriginStringMatch(), func(existing *envoytypematcher.StringMatcher) bool {
			return proto.Equal(existing, m)
		}) {
			out.AllowOriginStringMatch = append(out.AllowOriginStringMatch, proto.Clone(m).(*envoytypematcher.StringMatcher))
		}
	}
	if out.GetAllowMethods() == "" {
		out.AllowMethods = fallback.GetAllowMethods()
	}
	if out.GetAllowHeaders() == "" {
		out.AllowHeaders = fallback.GetAllowHeaders()
	}
	if out.GetExposeHeaders() == "" {
		out.ExposeHeaders = fallback.GetExposeHeaders()
	}
	if out.GetMaxAge() == "" {
		out.MaxAge = fallback.GetMaxAge()
	}
	if out.GetAllowCredentials() == nil && fallback.GetAllowCredentials() != nil {
		out.AllowCredentials = proto.Clone(fallback.GetAllowCredentials()).(*wrapperspb.BoolValue)
	}
	if out.GetAllowPrivateNetworkAccess() == nil && fallback.GetAllowPrivateNetworkAccess() != nil {
		out.AllowPrivateNetworkAccess = proto.Clone(fallback.GetAllowPrivateNetworkAccess()).(*wrapperspb.BoolValue)
	}
	if out.GetForwardNotMatchingPreflights() == nil && fallback.GetForwardNotMatchingPreflights() != nil {
		out.ForwardNotMatchingPreflights = proto.Clone(fallback.GetForwardNotMatchingPreflights()).(*wrapperspb.BoolValue)
	}
	if out.GetFilterEnabled() == nil && fallback.GetFilterEnabled() != nil {
		out.FilterEnabled = proto.Clone(fallback.GetFilterEnabled()).(*envoycorev3.RuntimeFractionalPercent)
	}
	if out.GetShadowEnabled() == nil && fallback.GetShadowEnabled() != nil {
		out.ShadowEnabled = proto.Clone(fallback.GetShadowEnabled()).(*envoycorev3.RuntimeFractionalPercent)
	}
	return out
}

func mergeCSRF(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[csrfIR]{
		Get: func(spec *trafficPolicySpecIr) *csrfIR { return spec.csrf },
		Set: func(spec *trafficPolicySpecIr, val *csrfIR) { spec.csrf = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "csrf")
}

func mergeGRPCWeb(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[grpcWebIR]{
		Get: func(spec *trafficPolicySpecIr) *grpcWebIR { return spec.grpcWeb },
		Set: func(spec *trafficPolicySpecIr, val *grpcWebIR) { spec.grpcWeb = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "grpcWeb")
}

func mergeHeaderModifiers(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[headerModifiersIR]{
		Get: func(spec *trafficPolicySpecIr) *headerModifiersIR { return spec.headerModifiers },
		Set: func(spec *trafficPolicySpecIr, val *headerModifiersIR) { spec.headerModifiers = val },
	}
	if !policy.IsMergeable(p1.spec.headerModifiers, p2.spec.headerModifiers, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedDeepMerge, policy.OverridableDeepMerge:
		var merged *header_mutationv3.HeaderMutationPerRoute
		if opts.Strategy == policy.AugmentedDeepMerge {
			merged = deepMergeHeaderMutations(p1.spec.headerModifiers.policy, p2.spec.headerModifiers.policy)
		} else {
			merged = deepMergeHeaderMutations(p2.spec.headerModifiers.policy, p1.spec.headerModifiers.policy)
		}
		p1.spec.headerModifiers = &headerModifiersIR{policy: merged}
		mergeOrigins.Append("headerModifiers", p2Ref, p2MergeOrigins)

	default:
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "headerModifiers")
	}
}

func deepMergeHeaderMutations(preferred, fallback *header_mutationv3.HeaderMutationPerRoute) *header_mutationv3.HeaderMutationPerRoute {
	out := &header_mutationv3.HeaderMutationPerRoute{
		Mutations: &header_mutationv3.Mutations{
			RequestMutations:  mergeHeaderMutationSlice(preferred.GetMutations().GetRequestMutations(), fallback.GetMutations().GetRequestMutations()),
			ResponseMutations: mergeHeaderMutationSlice(preferred.GetMutations().GetResponseMutations(), fallback.GetMutations().GetResponseMutations()),
		},
	}
	if len(out.Mutations.RequestMutations) == 0 && len(out.Mutations.ResponseMutations) == 0 {
		out.Mutations = nil
	}
	return out
}

func mergeHeaderMutationSlice(preferred, fallback []*mutation_rulesv3.HeaderMutation) []*mutation_rulesv3.HeaderMutation {
	out := make([]*mutation_rulesv3.HeaderMutation, 0, len(preferred)+len(fallback))
	seenHeaders := make(sets.Set[string], len(preferred))
	for _, m := range preferred {
		out = append(out, proto.Clone(m).(*mutation_rulesv3.HeaderMutation))
		if name := headerMutationTarget(m); name != "" {
			seenHeaders.Insert(name)
		}
	}
	for _, m := range fallback {
		if name := headerMutationTarget(m); name != "" && seenHeaders.Has(name) {
			continue
		}
		out = append(out, proto.Clone(m).(*mutation_rulesv3.HeaderMutation))
	}
	return out
}

func headerMutationTarget(m *mutation_rulesv3.HeaderMutation) string {
	if m == nil {
		return ""
	}
	if a := m.GetAppend(); a != nil && a.GetHeader() != nil {
		return strings.ToLower(a.GetHeader().GetKey())
	}
	if r := m.GetRemove(); r != "" {
		return strings.ToLower(r)
	}
	return ""
}

func mergeRequestMirror(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[requestMirrorIR]{
		Get: func(spec *trafficPolicySpecIr) *requestMirrorIR { return spec.requestMirror },
		Set: func(spec *trafficPolicySpecIr, val *requestMirrorIR) { spec.requestMirror = val },
	}

	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "requestMirror")
}

func mergeBuffer(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[bufferIR]{
		Get: func(spec *trafficPolicySpecIr) *bufferIR { return spec.buffer },
		Set: func(spec *trafficPolicySpecIr, val *bufferIR) { spec.buffer = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "buffer")
}

func mergeHTTPUpgrade(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[httpUpgradeIR]{
		Get: func(spec *trafficPolicySpecIr) *httpUpgradeIR { return spec.httpUpgrade },
		Set: func(spec *trafficPolicySpecIr, val *httpUpgradeIR) { spec.httpUpgrade = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "httpUpgrade")
}

func bufferEnabled(buffer *bufferIR) bool {
	return buffer != nil && buffer.perRoute != nil && buffer.perRoute.GetBuffer() != nil
}

// resolveBufferHTTPUpgradeConflict enforces the Envoy constraint that an
// upgraded stream cannot also use the HTTP buffer filter. It runs after all
// fields have been merged so the winner is selected according to the policy
// precedence without one field merger undoing the decision of another. Its
// callers supply inputs that already satisfy this invariant: construction
// rejects a single policy containing both fields, and each prior fold was
// reconciled here.
func resolveBufferHTTPUpgradeConflict(
	p1, p2 *TrafficPolicy,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	p1HadBuffer, p1HadHTTPUpgrade bool,
) {
	if !bufferEnabled(p1.spec.buffer) || p1.spec.httpUpgrade == nil {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedShallowMerge, policy.AugmentedDeepMerge:
		switch {
		case p1HadHTTPUpgrade:
			p1.spec.buffer = nil
			delete(mergeOrigins, "buffer")
		case p1HadBuffer:
			p1.spec.httpUpgrade = nil
			delete(mergeOrigins, "httpUpgrade")
		}
	case policy.OverridableShallowMerge, policy.OverridableDeepMerge:
		switch {
		case bufferEnabled(p2.spec.buffer):
			p1.spec.httpUpgrade = nil
			delete(mergeOrigins, "httpUpgrade")
		case p2.spec.httpUpgrade != nil:
			p1.spec.buffer = nil
			delete(mergeOrigins, "buffer")
		}
	}
}

func mergeAutoHostRewrite(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[autoHostRewriteIR]{
		Get: func(spec *trafficPolicySpecIr) *autoHostRewriteIR { return spec.autoHostRewrite },
		Set: func(spec *trafficPolicySpecIr, val *autoHostRewriteIR) { spec.autoHostRewrite = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "autoHostRewrite")
}

func mergeStatPrefix(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[statPrefixIR]{
		Get: func(spec *trafficPolicySpecIr) *statPrefixIR { return spec.statPrefix },
		Set: func(spec *trafficPolicySpecIr, val *statPrefixIR) { spec.statPrefix = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "statPrefix")
}

func mergeTimeouts(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[timeoutsIR]{
		Get: func(spec *trafficPolicySpecIr) *timeoutsIR { return spec.timeouts },
		Set: func(spec *trafficPolicySpecIr, val *timeoutsIR) { spec.timeouts = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "timeouts")
}

func mergeRBAC(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[rbacIR]{
		Get: func(spec *trafficPolicySpecIr) *rbacIR { return spec.rbac },
		Set: func(spec *trafficPolicySpecIr, val *rbacIR) { spec.rbac = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "rbac")
}

func mergeAPIKeyAuth(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[apiKeyAuthIR]{
		Get: func(spec *trafficPolicySpecIr) *apiKeyAuthIR { return spec.apiKeyAuth },
		Set: func(spec *trafficPolicySpecIr, val *apiKeyAuthIR) { spec.apiKeyAuth = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "apiKeyAuth")
}

func mergeRetry(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[retryIR]{
		Get: func(spec *trafficPolicySpecIr) *retryIR { return spec.retry },
		Set: func(spec *trafficPolicySpecIr, val *retryIR) { spec.retry = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "retry")
}

func mergeInternalRedirect(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[internalRedirectIR]{
		Get: func(spec *trafficPolicySpecIr) *internalRedirectIR { return spec.internalRedirect },
		Set: func(spec *trafficPolicySpecIr, val *internalRedirectIR) { spec.internalRedirect = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "internalRedirect")
}

func mergeBasicAuth(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[basicAuthIR]{
		Get: func(spec *trafficPolicySpecIr) *basicAuthIR { return spec.basicAuth },
		Set: func(spec *trafficPolicySpecIr, val *basicAuthIR) { spec.basicAuth = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "basicAuth")
}

func mergeURLRewrite(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[urlRewriteIR]{
		Get: func(spec *trafficPolicySpecIr) *urlRewriteIR { return spec.urlRewrite },
		Set: func(spec *trafficPolicySpecIr, val *urlRewriteIR) { spec.urlRewrite = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "urlRewrite")
}

func mergeRouteTracing(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[routeTracingIR]{
		Get: func(spec *trafficPolicySpecIr) *routeTracingIR { return spec.tracing },
		Set: func(spec *trafficPolicySpecIr, val *routeTracingIR) { spec.tracing = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "tracing")
}

func mergeFaultInjection(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	_ TrafficPolicyMergeOpts,
) {
	accessor := fieldAccessor[faultInjectionIR]{
		Get: func(spec *trafficPolicySpecIr) *faultInjectionIR { return spec.faultInjection },
		Set: func(spec *trafficPolicySpecIr, val *faultInjectionIR) { spec.faultInjection = val },
	}
	defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "faultInjection")
}

func mergeHttpACL(
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	tpOpts TrafficPolicyMergeOpts,
) {
	if tpOpts.ACL != "" {
		// merge override (e.g. from PolicyMerge setting)
		opts.Strategy = policy.ToInternalMergeStrategy(tpOpts.ACL)
	} else if opts.SameHierarchy {
		// if there is not policyMerge setting override
		// default to deep merge, only fallback to shallow merge when there
		// is a conflict
		opts.Strategy = policy.AugmentedDeepMerge
	}

	if !policy.IsMergeable(p1.spec.httpACL, p2.spec.httpACL, opts) {
		return
	}

	accessor := fieldAccessor[httpACLIR]{
		Get: func(spec *trafficPolicySpecIr) *httpACLIR { return spec.httpACL },
		Set: func(spec *trafficPolicySpecIr, val *httpACLIR) { spec.httpACL = val },
	}

	switch opts.Strategy {
	case policy.AugmentedShallowMerge, policy.OverridableShallowMerge:
		defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "httpACL")

	case policy.AugmentedDeepMerge, policy.OverridableDeepMerge:
		p1HasHttpACL := true
		if p1.spec.httpACL == nil {
			p1HasHttpACL = false
			filterCfg, _ := utils.MessageToAny(&wrapperspb.StringValue{Value: "{}"})
			p1.spec.httpACL = &httpACLIR{config: &dynamicmodulesv3.DynamicModuleFilterPerRoute{
				DynamicModuleConfig: &extensiondynamicmodulev3.DynamicModuleConfig{
					Name: httpACLModuleName,
				},
				FilterName:         httpACLFilterName,
				PerRouteConfigName: httpACLFilterName, //nolint:staticcheck // SA1019: PerRouteConfigName is kept for legacy migration purposes
				FilterConfig:       filterCfg,
			}}
		}

		// At this point, p2.spec.httpACL cannot be nil for DeepMerge. isMergeable() above
		// would have caught that and return early

		p1Json, err := utils.AnyToJson(p1.spec.httpACL.config.FilterConfig)
		if err != nil {
			logger.Error("failed to convert p1 httpACL config to json", "error", err.Error())
			return
		}
		p2Json, err := utils.AnyToJson(p2.spec.httpACL.config.FilterConfig)
		if err != nil {
			logger.Error("failed to convert p2 httpACL config to json", "error", err.Error())
			return
		}

		var anyMsg *anypb.Any
		if !p1HasHttpACL || p1Json == nil {
			anyMsg, err = utils.JsonToAny(p2Json)
		} else if p2Json == nil {
			return
		} else {
			p1Map, ok1 := p1Json.(map[string]any)
			p2Map, ok2 := p2Json.(map[string]any)
			if !ok1 || !ok2 {
				logger.Error("failed to cast httpACL json to map[string]any")
				return
			}
			conflicts := detectHttpACLMergeConflict(p1Map, p2Map)
			if len(conflicts) > 0 {
				for _, c := range conflicts {
					logger.Warn("httpACL deep merge conflict", "policy", p2Ref, "conflict", c.Error())
				}
				logger.Warn("httpACL deep merge conflict. Falling back to shallow merge")
				if !p1HasHttpACL {
					p1.spec.httpACL = nil
				}
				switch opts.Strategy {
				case policy.AugmentedDeepMerge:
					opts.Strategy = policy.AugmentedShallowMerge
				case policy.OverridableDeepMerge:
					opts.Strategy = policy.OverridableShallowMerge
				}
				defaultMerge(p1, p2, p2Ref, p2MergeOrigins, opts, mergeOrigins, accessor, "httpACL")
				return
			}
			var mergedMap map[string]any
			if opts.Strategy == policy.OverridableDeepMerge {
				mergeHttpACLJsonInPlace(p2Map, p1Map)
				mergedMap = p2Map
			} else {
				mergeHttpACLJsonInPlace(p1Map, p2Map)
				mergedMap = p1Map
			}
			anyMsg, err = utils.JsonToAny(mergedMap)
		}
		if err != nil {
			logger.Error("failed to convert merged httpACL json to any", "error", err.Error())
			return
		}

		p1.spec.httpACL = &httpACLIR{
			config: copyWithFilterConfig(p1.spec.httpACL.config, anyMsg),
		}
		mergeOrigins.Append("httpACL", p2Ref, p2MergeOrigins)

	default:
		logger.Warn("unsupported merge strategy for httpACL policy", "strategy", opts.Strategy, "policy", p2Ref)
	}
}

func detectHttpACLMergeConflict(m1, m2 map[string]any) []error {
	var conflicts []error

	// defaultAction: m1 wins; detect conflict if values differ
	da1, hasDA1 := m1["defaultAction"].(string)
	da2, hasDA2 := m2["defaultAction"].(string)
	if !hasDA1 || !hasDA2 {
		conflicts = append(conflicts, errors.New("defaultAction not set"))
	} else if da1 != da2 {
		conflicts = append(conflicts, fmt.Errorf("defaultAction conflict: %q vs %q", da1, da2))
	}

	dr1, hasDR1 := m1["denyResponse"].(map[string]any)
	dr2, hasDR2 := m2["denyResponse"].(map[string]any)
	if !hasDR1 || !hasDR2 {
		return conflicts
	}

	sc1, hasSC1 := dr1["statusCode"]
	sc2, hasSC2 := dr2["statusCode"]
	if hasSC1 && hasSC2 && sc1 != sc2 {
		conflicts = append(conflicts, fmt.Errorf("denyResponse.statusCode conflict: %v vs %v", sc1, sc2))
	}

	name1, hasName1 := dr1["blockedByHeaderName"]
	name2, hasName2 := dr2["blockedByHeaderName"]
	if hasName1 && hasName2 && name1 != name2 {
		conflicts = append(conflicts, fmt.Errorf("denyResponse.blockedByHeaderName conflict: %q vs %q", name1, name2))
	}

	return conflicts
}

// mergeHttpACLJsonInPlace merges m2 into m1, rules and denyResponse.headers from both are unioned (m1 rules first).
func mergeHttpACLJsonInPlace(m1, m2 map[string]any) {
	// defaultAction should always be set and we already verified that in
	// detectHttpACLConflicts() if not, so we are always using the one from m1

	// rules: union (m1 rules first)
	rules1, ok1 := m1["rules"].([]any)
	rules2, ok2 := m2["rules"].([]any)
	if !ok1 && ok2 {
		m1["rules"] = rules2
	} else if ok1 && ok2 {
		m1["rules"] = append(rules1, rules2...)
	}

	// denyResponse:
	// we already detected status conflict in detectHttpACLConflicts()
	// so we are always using the status from m1. headers are unions
	dr2, hasDR2 := m2["denyResponse"].(map[string]any)
	if !hasDR2 {
		return
	}
	dr1, hasDR1 := m1["denyResponse"].(map[string]any)
	if !hasDR1 {
		m1["denyResponse"] = dr2
		return
	}

	if _, ok := dr1["blockedByHeaderName"]; !ok {
		if v, ok := dr2["blockedByHeaderName"]; ok {
			dr1["blockedByHeaderName"] = v
		}
	}
	hdrs1, hOK1 := dr1["headers"].([]any)
	hdrs2, hOK2 := dr2["headers"].([]any)
	if !hOK1 && hOK2 {
		dr1["headers"] = hdrs2
	} else if hOK1 && hOK2 {
		dr1["headers"] = append(hdrs1, hdrs2...)
	}
}

// fieldAccessor defines how to access and set a field on trafficPolicySpecIr
type fieldAccessor[T any] struct {
	Get func(*trafficPolicySpecIr) *T
	Set func(*trafficPolicySpecIr, *T)
}

// defaultMerge is a generic merge function that can handle any field on TrafficPolicy.spec.
// It should be used when the policy being merged does not support deep merging or custom merge logic.
func defaultMerge[T any](
	p1, p2 *TrafficPolicy,
	p2Ref *ir.AttachedPolicyRef,
	p2MergeOrigins ir.MergeOrigins,
	opts policy.MergeOptions,
	mergeOrigins ir.MergeOrigins,
	accessor fieldAccessor[T],
	fieldName string,
) {
	p1Field := accessor.Get(&p1.spec)
	p2Field := accessor.Get(&p2.spec)

	if !policy.IsMergeable(p1Field, p2Field, opts) {
		return
	}

	switch opts.Strategy {
	case policy.AugmentedDeepMerge:
		if p1Field != nil {
			return
		}
		fallthrough // can override p1 if it is unset

	case policy.AugmentedShallowMerge, policy.OverridableShallowMerge, policy.OverridableDeepMerge:
		// A field without a deep merge conflicts as a whole, so OverridableDeepMerge
		// prefers p2 just like OverridableShallowMerge.
		// p1's field now aliases p2's IR, which is shared KRT output: a later deep merge
		// into p1 must copy before writing. See the note on copyForMerge.
		accessor.Set(&p1.spec, p2Field)
		mergeOrigins.SetOne(fieldName, p2Ref, p2MergeOrigins)

	default:
		logger.Warn("unsupported merge strategy for policy", "strategy", opts.Strategy, "policy", p2Ref, "field", fieldName)
	}
}
