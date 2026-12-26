package trafficpolicy

import (
	"context"
	"fmt"
	"time"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	extensiondynamicmodulev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/dynamic_modules/v3"
	envoy_api_key_auth_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/api_key_auth/v3"
	envoy_basic_auth_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/basic_auth/v3"
	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	envoy_csrf_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/csrf/v3"
	dynamicmodulesv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/dynamic_modules/v3"
	faulthttpv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/fault/v3"
	header_mutationv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/header_mutation/v3"
	localratelimitv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/local_ratelimit/v3"
	envoyrbacv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/rbac/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoy_wellknown "github.com/envoyproxy/go-control-plane/pkg/wellknown"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/policy"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	pluginsdkutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/validator"
)

const (
	rustformationFilterNamePrefix  = "dynamic_modules/simple_mutations"
	localRateLimitFilterNamePrefix = "ratelimit/local"
	localRateLimitStatPrefix       = "http_local_rate_limiter"
	rateLimitFilterNamePrefix      = "ratelimit"
	rbacFilterNamePrefix           = "envoy.filters.http.rbac"
)

var logger = logging.New("plugin/trafficpolicy")

// from envoy code:
// If the field `config` is configured but is empty, we treat the filter is enabled
// explicitly.
// see: https://github.com/envoyproxy/envoy/blob/8ed93ef372f788456b708fc93a7e54e17a013aa7/source/common/router/config_impl.cc#L2552
func EnableFilterPerRoute() *envoyroutev3.FilterConfig {
	return &envoyroutev3.FilterConfig{Config: &anypb.Any{}}
}

func DisableFilterPerRoute() *envoyroutev3.FilterConfig {
	return &envoyroutev3.FilterConfig{Config: &anypb.Any{}, Disabled: true}
}

// DisableFilterPerRouteOptional disables a filter on a route, marking the config optional so
// Envoy ignores it when the named filter is absent from the chain. Used when a route must
// disable a set of filters that may not all be present (e.g. multiple compression codecs).
func DisableFilterPerRouteOptional() *envoyroutev3.FilterConfig {
	return &envoyroutev3.FilterConfig{Config: &anypb.Any{}, Disabled: true, IsOptional: true}
}

// PolicySubIR documents the expected interface that all policy sub-IRs should implement.
type PolicySubIR interface {
	// Equals compares this policy with another policy
	Equals(other PolicySubIR) bool

	// Validate performs PGV validation on the policy
	Validate() error

	// TODO: Merge. Just awkward as we won't be using the actual method type.
}

type TrafficPolicy struct {
	ct   time.Time
	spec trafficPolicySpecIr
}

type trafficPolicySpecIr struct {
	buffer           *bufferIR
	extProc          *extprocIR
	rustformation    *rustformationIR
	extAuth          *extAuthIR
	localRateLimit   *localRateLimitIR
	globalRateLimit  *globalRateLimitIR
	cors             *corsIR
	csrf             *csrfIR
	headerModifiers  *headerModifiersIR
	requestMirror    *requestMirrorIR
	autoHostRewrite  *autoHostRewriteIR
	retry            *retryIR
	timeouts         *timeoutsIR
	internalRedirect *internalRedirectIR
	rbac             *rbacIR
	jwt              *jwtIr
	compression      *compressionIR
	decompression    *decompressionIR
	basicAuth        *basicAuthIR
	urlRewrite       *urlRewriteIR
	apiKeyAuth       *apiKeyAuthIR
	oauth2           *oauthIR
	tracing          *routeTracingIR
	faultInjection   *faultInjectionIR
	httpACL          *httpACLIR
	statPrefix       *statPrefixIR
	httpUpgrade      *httpUpgradeIR
	grpcWeb          *grpcWebIR
}

func (d *TrafficPolicy) CreationTime() time.Time {
	return d.ct
}

func (d *TrafficPolicy) Equals(in any) bool {
	d2, ok := in.(*TrafficPolicy)
	if !ok {
		return false
	}
	if d.ct != d2.ct {
		return false
	}

	if !d.spec.rustformation.Equals(d2.spec.rustformation) {
		return false
	}
	if !d.spec.extAuth.Equals(d2.spec.extAuth) {
		return false
	}
	if !d.spec.extProc.Equals(d2.spec.extProc) {
		return false
	}
	if !d.spec.localRateLimit.Equals(d2.spec.localRateLimit) {
		return false
	}
	if !d.spec.globalRateLimit.Equals(d2.spec.globalRateLimit) {
		return false
	}
	if !d.spec.cors.Equals(d2.spec.cors) {
		return false
	}
	if !d.spec.csrf.Equals(d2.spec.csrf) {
		return false
	}
	if !d.spec.headerModifiers.Equals(d2.spec.headerModifiers) {
		return false
	}
	if !d.spec.requestMirror.Equals(d2.spec.requestMirror) {
		return false
	}
	if !d.spec.autoHostRewrite.Equals(d2.spec.autoHostRewrite) {
		return false
	}
	if !d.spec.buffer.Equals(d2.spec.buffer) {
		return false
	}
	if !d.spec.retry.Equals(d2.spec.retry) {
		return false
	}
	if !d.spec.timeouts.Equals(d2.spec.timeouts) {
		return false
	}
	if !d.spec.internalRedirect.Equals(d2.spec.internalRedirect) {
		return false
	}
	if !d.spec.rbac.Equals(d2.spec.rbac) {
		return false
	}
	if !d.spec.jwt.Equals(d2.spec.jwt) {
		return false
	}
	if !d.spec.compression.Equals(d2.spec.compression) {
		return false
	}
	if !d.spec.decompression.Equals(d2.spec.decompression) {
		return false
	}
	if !d.spec.basicAuth.Equals(d2.spec.basicAuth) {
		return false
	}
	if !d.spec.urlRewrite.Equals(d2.spec.urlRewrite) {
		return false
	}
	if !d.spec.apiKeyAuth.Equals(d2.spec.apiKeyAuth) {
		return false
	}
	if !d.spec.oauth2.Equals(d2.spec.oauth2) {
		return false
	}
	if !d.spec.tracing.Equals(d2.spec.tracing) {
		return false
	}
	if !d.spec.faultInjection.Equals(d2.spec.faultInjection) {
		return false
	}
	if !d.spec.httpACL.Equals(d2.spec.httpACL) {
		return false
	}
	if !d.spec.statPrefix.Equals(d2.spec.statPrefix) {
		return false
	}
	if !d.spec.httpUpgrade.Equals(d2.spec.httpUpgrade) {
		return false
	}
	if !d.spec.grpcWeb.Equals(d2.spec.grpcWeb) {
		return false
	}
	return true
}

// Validate performs PGV (protobuf-generated validation) validation by delegating
// to each policy sub-IR's Validate() method. This follows the exact same pattern as the Equals() method.
// PGV validation is always performed regardless of route replacement mode.
func (p *TrafficPolicy) Validate() error {
	var validators []func() error
	validators = append(validators, p.spec.rustformation.Validate)
	validators = append(validators, p.spec.localRateLimit.Validate)
	validators = append(validators, p.spec.globalRateLimit.Validate)
	validators = append(validators, p.spec.extProc.Validate)
	validators = append(validators, p.spec.extAuth.Validate)
	validators = append(validators, p.spec.csrf.Validate)
	validators = append(validators, p.spec.cors.Validate)
	validators = append(validators, p.spec.headerModifiers.Validate)
	validators = append(validators, p.spec.requestMirror.Validate)
	validators = append(validators, p.spec.buffer.Validate)
	validators = append(validators, p.spec.retry.Validate)
	validators = append(validators, p.spec.timeouts.Validate)
	validators = append(validators, p.spec.autoHostRewrite.Validate)
	validators = append(validators, p.spec.rbac.Validate)
	validators = append(validators, p.spec.jwt.Validate)
	validators = append(validators, p.spec.compression.Validate)
	validators = append(validators, p.spec.decompression.Validate)
	validators = append(validators, p.spec.basicAuth.Validate)
	validators = append(validators, p.spec.urlRewrite.Validate)
	validators = append(validators, p.spec.apiKeyAuth.Validate)
	validators = append(validators, p.spec.oauth2.Validate)
	validators = append(validators, p.spec.tracing.Validate)
	validators = append(validators, p.spec.faultInjection.Validate)
	validators = append(validators, p.spec.httpACL.Validate)
	validators = append(validators, p.spec.internalRedirect.Validate)
	validators = append(validators, p.spec.statPrefix.Validate)
	validators = append(validators, p.spec.httpUpgrade.Validate)
	validators = append(validators, p.spec.grpcWeb.Validate)
	for _, validator := range validators {
		if err := validator(); err != nil {
			return err
		}
	}
	return nil
}

type trafficPolicyPluginGwPass struct {
	reporter reporter.Reporter
	ir.UnimplementedProxyTranslationPass

	// This is used to determine if the `dev.kgateway.auth_policy:auth_succeeded=true` dynamic metadata
	// should be set on routes that have been successfully authenticated
	enableAuthMetadata bool

	setTransformationInChain map[string]bool // TODO(nfuden): make this multi stage
	localRateLimitInChain    map[string]*localratelimitv3.LocalRateLimit
	extAuthPerProvider       ProviderNeededMap
	extProcPerProvider       ProviderNeededMap
	jwtPerProvider           ProviderNeededMap
	rateLimitPerProvider     ProviderNeededMap
	oauth2PerProvider        ProviderNeededMap
	rbacInChain              map[string]*envoyrbacv3.RBAC
	corsInChain              map[string]*corsv3.Cors
	csrfInChain              map[string]*envoy_csrf_v3.CsrfPolicy
	headerMutationInChain    map[string]*header_mutationv3.HeaderMutationPerRoute
	// Route names we've already applied requestMirror settings to on this pass, so the first
	// (most-specific) policy owns the whole block and later ones skip. Route names are unique within a
	// pass, so the name is a safe key.
	requestMirrorConfigured map[string]struct{}
	bufferInChain           map[string]*bufferChainEntry
	diskBufferInChain       map[string]*diskBufferChainEntry
	compressorInChain       map[string][]compressorEntry
	decompressorInChain     map[string][]decompressorEntry
	basicAuthInChain        map[string]*envoy_basic_auth_v3.BasicAuth
	apiKeyAuthInChain       map[string]*envoy_api_key_auth_v3.ApiKeyAuth
	faultInChain            map[string]*faulthttpv3.HTTPFault
	httpACLInChain          map[string]bool
	grpcWebInChain          map[string]bool
	// maps secret name to secret in case the same secret is referenced in multiple attachment points (e.g., vhost and route)
	secrets map[string]*envoytlsv3.Secret
}

var _ ir.ProxyTranslationPass = &trafficPolicyPluginGwPass{}

func NewPlugin(ctx context.Context, commoncol *collections.CommonCollections, mergeSettings string, v validator.Validator) sdk.Plugin {
	cli := kclient.NewFilteredDelayed[*kgateway.TrafficPolicy](
		commoncol.Client,
		wellknown.TrafficPolicyGVR,
		kclient.Filter{ObjectFilter: commoncol.Client.ObjectFilter()},
	)
	col := krt.WrapClient(cli, commoncol.KrtOpts.ToOptions("TrafficPolicy")...)
	gk := wellknown.TrafficPolicyGVK.GroupKind()

	constructor := NewTrafficPolicyConstructor(ctx, commoncol)

	// TrafficPolicy IR will have TypedConfig -> implement backendroute method to add prompt guard, etc.
	policyCol := krt.NewCollection(col, func(krtctx krt.HandlerContext, policyCR *kgateway.TrafficPolicy) *ir.PolicyWrapper {
		objSrc := ir.ObjectSource{
			Group:     gk.Group,
			Kind:      gk.Kind,
			Namespace: policyCR.Namespace,
			Name:      policyCR.Name,
		}

		policyIR, errors := constructor.ConstructIR(krtctx, policyCR)
		if err := validateWithValidationLevel(ctx, policyIR, v, commoncol.Settings.ValidationMode, commoncol.Settings.EnableAuthMetadata); err != nil {
			logger.Error("validation failed", "policy", policyCR.Name, "error", err)
			errors = append(errors, err)
		}
		precedenceWeight, err := pluginsdkutils.ParsePrecedenceWeightAnnotation(policyCR.Annotations, apiannotations.PolicyPrecedenceWeight)
		if err != nil {
			errors = append(errors, err)
		}

		pol := &ir.PolicyWrapper{
			ObjectSource:     objSrc,
			Policy:           policyCR,
			PolicyIR:         policyIR,
			TargetRefs:       pluginsdkutils.TargetRefsToPolicyRefsWithSectionName(policyCR.Spec.TargetRefs, policyCR.Spec.TargetSelectors),
			Errors:           errors,
			PrecedenceWeight: precedenceWeight,
		}
		return pol
	}, commoncol.KrtOpts.ToOptions("TrafficPolicyWrapper")...)

	return sdk.Plugin{
		ContributesPolicies: map[schema.GroupKind]sdk.PolicyPlugin{
			wellknown.TrafficPolicyGVK.GroupKind(): {
				NewGatewayTranslationPass: func(tctx ir.GwTranslationCtx, rep reporter.Reporter) ir.ProxyTranslationPass {
					return NewGatewayTranslationPass(tctx, rep, commoncol.Settings.EnableAuthMetadata)
				},
				Policies: policyCol,
				MergePolicies: func(pols []ir.PolicyAtt) ir.PolicyAtt {
					return policy.MergePolicies(pols, mergeTrafficPolicies, mergeSettings)
				},
				RegisterPolicyStatus: pluginutils.RegisterPolicyStatus(
					wellknown.TrafficPolicyGVK,
					col,
					cli,
					commoncol.ControllerName,
					func(o *kgateway.TrafficPolicy) gwv1.PolicyStatus { return o.Status },
					func(om metav1.ObjectMeta, st gwv1.PolicyStatus) *kgateway.TrafficPolicy {
						return &kgateway.TrafficPolicy{ObjectMeta: om, Status: st}
					},
				),
			},
		},
		ExtraHasSynced: constructor.HasSynced,
	}
}

func NewGatewayTranslationPass(tctx ir.GwTranslationCtx, reporter reporter.Reporter, enableAuthMetadata bool) ir.ProxyTranslationPass {
	return &trafficPolicyPluginGwPass{
		reporter:                 reporter,
		enableAuthMetadata:       enableAuthMetadata,
		setTransformationInChain: map[string]bool{},
		secrets:                  map[string]*envoytlsv3.Secret{},
	}
}

func (p *TrafficPolicy) Name() string {
	return "trafficpolicies"
}

func (p *trafficPolicyPluginGwPass) ApplyRouteConfigPlugin(
	pCtx *ir.RouteConfigContext,
	out *envoyroutev3.RouteConfiguration,
) {
	policy, ok := pCtx.Policy.(*TrafficPolicy)
	if !ok {
		return
	}

	p.handlePolicies(pCtx.FilterChainName, &pCtx.TypedFilterConfig, policy.spec)
	p.applyGatewayLevelPerRouteSettings(policy.spec, out)
}

func (p *trafficPolicyPluginGwPass) applyGatewayLevelPerRouteSettings(spec trafficPolicySpecIr, out *envoyroutev3.RouteConfiguration) {
	for _, vh := range out.VirtualHosts {
		p.applyPerRouteSettings(spec, vh.Routes)
	}
}

// applyPerRouteSettings applies the route-level settings of a policy (timeouts,
// retries, url rewrite, etc.) to each of the given routes. It is used when a
// policy attaches above the route level (at a Gateway or a Gateway listener
// section) so that the route-level settings still take effect on the routes it
// covers. Routes without a RouteAction (e.g. redirect/direct response) are
// skipped by handlePerRoutePolicies.
func (p *trafficPolicyPluginGwPass) applyPerRouteSettings(spec trafficPolicySpecIr, routes []*envoyroutev3.Route) {
	for _, route := range routes {
		if route.GetRoute() == nil {
			continue
		}
		p.handlePerRoutePolicies(spec, route)
	}
}

func (p *trafficPolicyPluginGwPass) ApplyVhostPlugin(
	pCtx *ir.VirtualHostContext,
	out *envoyroutev3.VirtualHost,
) {
	policy, ok := pCtx.Policy.(*TrafficPolicy)
	if !ok {
		return
	}

	// Apply the route-level settings to each route rather than to the vhost.
	// A Gateway listener section attaches at the vhost level, but settings such
	// as timeouts and retries are route-action-level in Envoy, so they must be
	// applied per route to take effect. A route-level value (set by a more
	// specific TrafficPolicy or a builtin HTTPRoute policy) fully overrides the
	// one applied here, and the "only set if not already set" guards in
	// handlePerRoutePolicies keep that precedence explicit.
	p.applyPerRouteSettings(policy.spec, out.Routes)

	p.handlePolicies(pCtx.FilterChainName, &pCtx.TypedFilterConfig, policy.spec)
}

// called 0 or more times
func (p *trafficPolicyPluginGwPass) ApplyForRoute(pCtx *ir.RouteContext, outputRoute *envoyroutev3.Route) error {
	policy, ok := pCtx.Policy.(*TrafficPolicy)
	if !ok {
		return nil
	}

	p.handlePerRoutePolicies(policy.spec, outputRoute)
	// Stat prefix is set on the Route itself (not the RouteAction) and needs the
	// route metadata from pCtx to resolve its template, so it is applied here
	// rather than in handlePerRoutePolicies.
	applyStatPrefix(policy.spec.statPrefix, pCtx, outputRoute)
	p.handlePolicies(pCtx.FilterChainName, &pCtx.TypedFilterConfig, policy.spec)

	return nil
}

func (p *trafficPolicyPluginGwPass) ApplyForRouteBackend(
	policy ir.PolicyIR,
	pCtx *ir.RouteBackendContext,
) error {
	rtPolicy, ok := policy.(*TrafficPolicy)
	if !ok {
		return nil
	}

	p.handlePolicies(pCtx.FilterChainName, &pCtx.TypedFilterConfig, rtPolicy.spec)

	return nil
}

// runAsUpstreamFilter returns true if the filter stage is after route
func runAsUpstreamFilter(filterStage filters.FilterStage[filters.WellKnownFilterStage]) bool {
	return filterStage.RelativeTo > filters.RouteStage ||
		(filterStage.RelativeTo == filters.RouteStage && filterStage.RelativeWeight > 0)
}

// called 1 time per listener
// if a plugin emits new filters, they must be with a plugin unique name.
// any filter returned from route config must be disabled, so it doesnt impact other routes.
func (p *trafficPolicyPluginGwPass) HttpFilters(_ ir.HttpFiltersContext, fcc ir.FilterChainCommon) ([]filters.StagedHttpFilter, error) {
	stagedFilters := []filters.StagedHttpFilter{}

	// Add Fault injection filter (FaultStage is the first stage in the filter chain).
	if f := p.faultInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(faultFilterName, f, filters.DuringStage(filters.FaultStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Add HTTP ACL filter immediately after FaultStage, before all other filters.
	if p.httpACLInChain[fcc.FilterChainName] {
		cfg := utils.MustMessageToAny(&wrapperspb.StringValue{
			Value: httpACLDefaultListenerJSON,
		})
		aclListenerCfg := &dynamicmodulesv3.DynamicModuleFilter{
			DynamicModuleConfig: &extensiondynamicmodulev3.DynamicModuleConfig{
				Name: httpACLModuleName,
			},
			FilterName:   httpACLFilterName,
			FilterConfig: cfg,
		}
		filter := filters.MustNewStagedFilter(httpACLFilterNamePrefix, aclListenerCfg, filters.AfterStage(filters.FaultStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Add global ExtProc disable filter when there are providers
	if len(p.extProcPerProvider.Providers[fcc.FilterChainName]) > 0 {
		// register the filter that sets metadata so that it can have overrides on the route level
		stagedFilters = AddDisableFilterIfNeeded(stagedFilters, extProcGlobalDisableFilterName, extProcGlobalDisableFilterMetadataNamespace)
	}
	// Add ExtProc filters for listener
	for _, provider := range p.extProcPerProvider.Providers[fcc.FilterChainName] {
		// Skip providers configured for after route — those are added as upstream http filters.
		if runAsUpstreamFilter(provider.FilterStage) {
			continue
		}

		extProcFilter := provider.Extension.ExtProc
		if extProcFilter == nil {
			continue
		}

		// Use FilterStageSpec.Weight for filter chain ordering.
		// PrecedenceWeight (from kgateway.dev/policy-weight annotation) is for
		// policy merge ordering, not filter chain ordering, so it is not used here.
		var weight int32
		if provider.Extension.FilterStage != nil {
			weight = provider.Extension.FilterStage.Weight
		}

		extProcName := extProcFilterName(provider.Name)
		stagedExtProcFilter := filters.MustNewStagedFilterWithWeight(
			extProcName,
			extProcFilter,
			provider.FilterStage,
			weight,
		)

		// handle the case where route level only should be fired
		stagedExtProcFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedExtProcFilter)
	}

	if p.setTransformationInChain[fcc.FilterChainName] {
		rustFilter := filters.MustNewStagedFilter(rustformationFilterNamePrefix,
			GenerateBlankTransformationConfig(),
			filters.BeforeStage(filters.AcceptedStage),
		)
		rustFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, rustFilter)
	}

	// Add global ExtAuth disable filter when there are providers
	if len(p.extAuthPerProvider.Providers[fcc.FilterChainName]) > 0 {
		// register the filter that sets metadata so that it can have overrides on the route level
		stagedFilters = AddDisableFilterIfNeeded(stagedFilters, ExtAuthGlobalDisableFilterName, ExtAuthGlobalDisableFilterMetadataNamespace)
		stagedFilters = AddAuthEnabledFilterIfNeeded(stagedFilters, ExtAuthEnabledFilterName, p.enableAuthMetadata)
	}
	// Add Ext_authz filter for listener
	for _, provider := range p.extAuthPerProvider.Providers[fcc.FilterChainName] {
		extAuthFilter := provider.Extension.ExtAuth
		if extAuthFilter == nil {
			continue
		}

		// add the specific auth filter
		// Note that although this configures the "envoy.filters.http.ext_authz" filter, we still want
		// the ordering to be during the AuthNStage because we are using this filter for authentication
		// purposes
		extauthName := extAuthFilterName(provider.Name)
		stagedExtAuthFilter := filters.MustNewStagedFilterWithWeight(extauthName,
			extAuthFilter,
			filters.DuringStage(filters.AuthNStage),
			provider.Extension.PrecedenceWeight,
		)

		stagedExtAuthFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedExtAuthFilter)
	}

	// Add OIDC filters for providers
	if len(p.oauth2PerProvider.Providers[fcc.FilterChainName]) > 0 {
		stagedFilters = AddAuthEnabledFilterIfNeeded(stagedFilters, OauthEnabledFilterName, p.enableAuthMetadata)
	}
	for _, provider := range p.oauth2PerProvider.Providers[fcc.FilterChainName] {
		oidcFilter := provider.Extension.OAuth2.cfg
		if oidcFilter == nil {
			continue
		}

		stagedFilter := filters.MustNewStagedFilterWithWeight(
			oauthFilterName(provider.Name),
			oidcFilter,
			// before JWT filter in AuthN stage which so that the ID token can be set by the OAuth2 filter that
			// the JWT filter can extract it from the cookies
			filters.BeforeStage(filters.AuthNStage),
			provider.Extension.PrecedenceWeight,
		)

		stagedFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedFilter)

		jwtFilter := provider.Extension.OAuth2.jwtCfg
		if jwtFilter == nil {
			continue
		}

		stagedJwtFilter := filters.MustNewStagedFilterWithWeight(
			oauthJWTFilterName(provider.Name),
			jwtFilter,
			filters.DuringStage(filters.AuthNStage),
			provider.Extension.PrecedenceWeight,
		)

		stagedJwtFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedJwtFilter)
	}

	if len(p.jwtPerProvider.Providers[fcc.FilterChainName]) > 0 {
		stagedFilters = AddDisableFilterIfNeeded(stagedFilters, jwtGlobalDisableFilterName, jwtGlobalDisableFilterMetadataNamespace)
		stagedFilters = AddAuthEnabledFilterIfNeeded(stagedFilters, JwtEnabledFilterName, p.enableAuthMetadata)
	}
	for _, provider := range p.jwtPerProvider.Providers[fcc.FilterChainName] {
		jwtFilter := provider.Extension.Jwt
		if jwtFilter == nil {
			continue
		}

		// add the specific jwt filter
		jwtName := jwtFilterName(provider.Name)
		stagedJwtFilter := filters.MustNewStagedFilter(
			jwtName,
			jwtFilter,
			filters.DuringStage(filters.AuthNStage),
		)

		stagedJwtFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedJwtFilter)
	}

	if f := p.localRateLimitInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(localRateLimitFilterNamePrefix, f, filters.DuringStage(filters.RateLimitStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Add global rate limit filters from providers
	for _, provider := range p.rateLimitPerProvider.Providers[fcc.FilterChainName] {
		rateLimitFilter := provider.Extension.RateLimit
		if rateLimitFilter == nil {
			continue
		}

		// add the specific rate limit filter with a unique name
		rateLimitName := getRateLimitFilterName(provider.Name)
		stagedRateLimitFilter := filters.MustNewStagedFilter(rateLimitName,
			rateLimitFilter,
			filters.DuringStage(filters.RateLimitStage),
		)
		stagedRateLimitFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedRateLimitFilter)
	}

	// Add Cors filter to enable cors for the listener.
	// Requires the cors policy to be set as typed_per_filter_config.
	if f := p.corsInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(envoy_wellknown.CORS, f, filters.DuringStage(filters.CorsStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	if f := p.csrfInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(csrfExtensionFilterName, f, filters.AfterStage(filters.CorsStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Add header mutation filter.
	if f := p.headerMutationInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(headerMutationFilterName, f, filters.DuringStage(filters.RouteStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Register the chain's single Buffer filter. It defaults to sitting immediately before
	// Rustformation so its per-route request limit is established before a body-parsing
	// transformation buffers data, and `buffer.filterStage` moves it earlier for chains that need
	// the limit to enforce ahead of another body-reading filter.
	if entry := p.bufferInChain[fcc.FilterChainName]; entry != nil {
		filter := filters.MustNewStagedFilter(
			bufferFilterName,
			entry.buffer,
			entry.filterStage(),
		)
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Register the chain's single disk-backed buffer filter, for buffer policies that set
	// storage.disk. Like the memory buffer filter it is disabled at the chain level and enabled
	// per route by typed_per_filter_config.
	if entry := p.diskBufferInChain[fcc.FilterChainName]; entry != nil {
		filter := filters.MustNewStagedFilter(
			fileSystemBufferFilterName,
			entry.config,
			entry.stage,
		)
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
	}

	// Mixing memory and disk buffer policies on one chain is rejected with an error. Both buffer
	// filters and every other filter of this plugin stay in the returned chain, so the error does
	// not drop size limits or unrelated filters such as authentication. A route can then end up
	// with both buffer filters enabled (for example a Gateway-level memory policy and a route-level
	// disk policy), in which case the stricter limit applies.
	var err error
	if p.mixedBufferStorage(fcc.FilterChainName) {
		err = fmt.Errorf("filter chain %s: %w", fcc.FilterChainName, errMixedBufferStorage)
	}

	if f := p.rbacInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(rbacFilterNamePrefix, f, filters.DuringStage(filters.AuthZStage))
		stagedFilters = append(stagedFilters, filter)
	}

	// Add compression and decompression filters after CORS
	stagedFilters = addCompressionFiltersIfNeeded(stagedFilters, p, fcc.FilterChainName)
	// Add the gRPC-Web filter after CORS and the compression filters
	stagedFilters = addGRPCWebFilterIfNeeded(stagedFilters, p, fcc.FilterChainName)
	// Add Basic Auth filter
	if f := p.basicAuthInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(basicAuthFilterName, f, filters.DuringStage(filters.AuthNStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
		stagedFilters = AddAuthEnabledFilterIfNeeded(stagedFilters, BasicAuthEnabledFilterName, p.enableAuthMetadata)
	}

	// Add API key auth filter to the chain
	if f := p.apiKeyAuthInChain[fcc.FilterChainName]; f != nil {
		filter := filters.MustNewStagedFilter(apiKeyAuthFilterNamePrefix, f, filters.DuringStage(filters.AuthNStage))
		filter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, filter)
		stagedFilters = AddAuthEnabledFilterIfNeeded(stagedFilters, APIKeyAuthEnabledFilterName, p.enableAuthMetadata)
	}

	if len(stagedFilters) == 0 {
		return nil, err
	}

	return stagedFilters, err
}

func (p *trafficPolicyPluginGwPass) UpstreamHttpFilters(_ ir.HttpFiltersContext, fcc ir.FilterChainCommon) ([]filters.StagedUpstreamHttpFilter, error) {
	var stagedFilters []filters.StagedUpstreamHttpFilter

	for _, provider := range p.extProcPerProvider.Providers[fcc.FilterChainName] {
		// Only add extproc as upstream filter when stage is after route.
		if !runAsUpstreamFilter(provider.FilterStage) {
			continue
		}

		extProcFilter := provider.Extension.ExtProc
		if extProcFilter == nil {
			continue
		}

		// Use FilterStageSpec.Weight for filter chain ordering.
		// PrecedenceWeight (from kgateway.dev/policy-weight annotation) is for
		// policy merge ordering, not filter chain ordering, so it is not used here.
		var weight int32
		if provider.Extension.FilterStage != nil {
			weight = provider.Extension.FilterStage.Weight
		}

		extProcName := extProcFilterName(provider.Name)
		stagedExtProcFilter := filters.MustNewStagedUpstreamFilterWithWeight(
			extProcName,
			extProcFilter,
			filters.UpstreamHTTPFilterStage{RelativeTo: filters.TransformationStage},
			weight,
		)

		// handle the case where route level only should be fired
		stagedExtProcFilter.Filter.Disabled = true
		stagedFilters = append(stagedFilters, stagedExtProcFilter)
	}

	return stagedFilters, nil
}

func (p *trafficPolicyPluginGwPass) ResourcesToAdd() ir.Resources {
	resources := ir.Resources{}
	for _, secret := range p.secrets {
		resources.Secrets = append(resources.Secrets, secret)
	}
	return resources
}

// handlePolicies handles policies that are meant to be processed with the different
// ProxyTranslationPass Apply* methods
func (p *trafficPolicyPluginGwPass) handlePolicies(
	fcn string,
	typedFilterConfig *ir.TypedFilterConfigMap,
	spec trafficPolicySpecIr,
) {
	p.handleRustFormation(fcn, typedFilterConfig, spec.rustformation)

	// Apply ExtAuthz configuration if present
	// ExtAuth does not allow for most information such as destination
	// to be set at the route level so we need to smuggle info upwards.
	p.handleExtAuth(fcn, typedFilterConfig, spec.extAuth)
	p.handleExtProc(fcn, typedFilterConfig, spec.extProc)
	p.handleJwt(fcn, typedFilterConfig, spec.jwt)
	p.handleGlobalRateLimit(fcn, typedFilterConfig, spec.globalRateLimit)
	p.handleLocalRateLimit(fcn, typedFilterConfig, spec.localRateLimit)
	p.handleCors(fcn, typedFilterConfig, spec.cors)
	p.handleCsrf(fcn, typedFilterConfig, spec.csrf)
	p.handleHeaderModifiers(fcn, typedFilterConfig, spec.headerModifiers)
	p.handleBuffer(fcn, typedFilterConfig, spec.buffer)
	p.handleRBAC(fcn, typedFilterConfig, spec.rbac)
	p.handleCompression(fcn, typedFilterConfig, spec.compression)
	p.handleDecompression(fcn, typedFilterConfig, spec.decompression)
	p.handleBasicAuth(fcn, typedFilterConfig, spec.basicAuth)
	p.handleAPIKeyAuth(fcn, typedFilterConfig, spec.apiKeyAuth)
	p.handleOauth2(fcn, typedFilterConfig, spec.oauth2)
	p.handleFaultInjection(fcn, typedFilterConfig, spec.faultInjection)
	p.handleHttpACL(fcn, typedFilterConfig, spec.httpACL)
	p.handleGRPCWeb(fcn, typedFilterConfig, spec.grpcWeb)
}

// handlePerRoutePolicies handles policies that are meant to be processed at the route level
func (p *trafficPolicyPluginGwPass) handlePerRoutePolicies(
	spec trafficPolicySpecIr,
	out *envoyroutev3.Route,
) {
	// A parent route rule with a delegated backend will not have RouteAction set.
	// Routes with redirect/direct response also do not have RouteAction.
	if out.GetRoute() == nil {
		return
	}

	action := out.GetRoute()
	p.applyRequestMirror(spec.requestMirror, out)

	if spec.autoHostRewrite != nil && spec.autoHostRewrite.enabled != nil && spec.autoHostRewrite.enabled.GetValue() {
		// Only apply TrafficPolicy's AutoHostRewrite if built-in policy's AutoHostRewrite is not already set
		if action.GetHostRewriteSpecifier() == nil {
			action.HostRewriteSpecifier = &envoyroutev3.RouteAction_AutoHostRewrite{
				AutoHostRewrite: spec.autoHostRewrite.enabled,
			}
		}
	}

	if spec.timeouts != nil {
		// Only set idle timeout if not already set (route policy takes precedence)
		if action.GetIdleTimeout() == nil {
			action.IdleTimeout = spec.timeouts.routeStreamIdleTimeout
		}
		// Only set the route timeout if it is not already set, which implies that it was
		// set by the builtin HTTPRouteTimeouts policy
		if action.GetTimeout() == nil {
			action.Timeout = spec.timeouts.routeTimeout
		}
	}

	applyRetryPolicy(spec.retry, out)

	if action.GetInternalRedirectPolicy() == nil && spec.internalRedirect != nil {
		action.InternalRedirectPolicy = spec.internalRedirect.policy
	}

	// Apply URL rewrite configuration
	applyURLRewrite(spec.urlRewrite, out)

	// Apply route-level tracing overrides
	p.handleRouteTracing(spec, out)

	applyHTTPUpgrade(spec.httpUpgrade, action)
}

func applyRetryPolicy(retry *retryIR, out *envoyroutev3.Route) {
	if retry == nil || out == nil {
		return
	}

	action := out.GetRoute()
	if action == nil {
		return
	}

	// Only set the retry policy if it is not already set, which implies that it was
	// set by the builtin HTTPRouteRetry policy or a more specific TrafficPolicy.
	if action.GetRetryPolicy() == nil {
		action.RetryPolicy = retry.policy
	}
}

func (p *trafficPolicyPluginGwPass) SupportsPolicyMerge() bool {
	return true
}
