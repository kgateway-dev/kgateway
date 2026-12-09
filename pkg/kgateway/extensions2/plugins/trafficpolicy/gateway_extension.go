package trafficpolicy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	xdscorev3 "github.com/cncf/xds/go/xds/core/v3"
	xdsmatcherv3 "github.com/cncf/xds/go/xds/type/matcher/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyratelimitv3 "github.com/envoyproxy/go-control-plane/envoy/config/ratelimit/v3"
	envoymatchingv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/common/matching/v3"
	envoycompositev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/composite/v3"
	envoy_ext_authz_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	envoyextprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	envoyjwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	ratev3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ratelimit/v3"
	envoynetworkv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/matching/common_inputs/network/v3"
	envoymetadatav3 "github.com/envoyproxy/go-control-plane/envoy/extensions/matching/input_matchers/metadata/v3"
	envoymatcherv3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	envoytypev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

type TrafficPolicyGatewayExtensionIR struct {
	// Name is this extension's KRT key, but it must still be compared: policy IRs embed a
	// *TrafficPolicyGatewayExtensionIR and delegate to this Equals (see extauth/extproc/jwt/
	// oauth2/global_rate_limit), and the name reaches the dataplane through providerName() as
	// the ext_proc/ext_authz filter name and per-route typed-config key. Two identically
	// configured extensions with different names produce different Envoy config.
	Name             string
	ExtAuth          *envoy_ext_authz_v3.ExtAuthz
	ExtProc          *envoymatchingv3.ExtensionWithMatcher
	RateLimit        *ratev3.RateLimit
	Jwt              *envoymatchingv3.ExtensionWithMatcher
	OAuth2           *oauthPerProviderConfig
	PrecedenceWeight int32
	FilterStage      *kgateway.FilterStageSpec
	Err              error
}

// ResourceName returns the unique name for this extension.
func (e TrafficPolicyGatewayExtensionIR) ResourceName() string {
	return e.Name
}

func (e TrafficPolicyGatewayExtensionIR) Equals(other TrafficPolicyGatewayExtensionIR) bool {
	if e.Name != other.Name {
		return false
	}
	if !proto.Equal(e.ExtAuth, other.ExtAuth) {
		return false
	}
	if !proto.Equal(e.ExtProc, other.ExtProc) {
		return false
	}
	if !proto.Equal(e.RateLimit, other.RateLimit) {
		return false
	}
	if !proto.Equal(e.Jwt, other.Jwt) {
		return false
	}
	if !e.OAuth2.Equals(other.OAuth2) {
		return false
	}
	if e.PrecedenceWeight != other.PrecedenceWeight {
		return false
	}
	if !reflect.DeepEqual(e.FilterStage, other.FilterStage) {
		return false
	}

	if e.Err == nil && other.Err != nil {
		return false
	}
	if e.Err != nil && other.Err == nil {
		return false
	}
	if (e.Err != nil && other.Err != nil) && e.Err.Error() != other.Err.Error() {
		return false
	}

	return true
}

// Validate performs PGV-based validation on the gateway extension components
func (e TrafficPolicyGatewayExtensionIR) Validate() error {
	if e.Err != nil {
		// If there's an error in the IR, validation doesn't make sense.
		return nil //nolint:nilerr // The stored IR error is reported separately; skip redundant validation.
	}
	if e.ExtAuth != nil {
		if err := e.ExtAuth.ValidateAll(); err != nil {
			return err
		}
	}
	if e.ExtProc != nil {
		if err := e.ExtProc.ValidateAll(); err != nil {
			return err
		}
	}
	if e.RateLimit != nil {
		if err := e.RateLimit.ValidateAll(); err != nil {
			return err
		}
	}
	if e.Jwt != nil {
		if err := e.Jwt.ValidateAll(); err != nil {
			return err
		}
	}
	return nil
}

func TranslateGatewayExtensionBuilder(
	ctx context.Context,
	commoncol *collections.CommonCollections,
) func(krtctx krt.HandlerContext, gExt ir.GatewayExtension) *TrafficPolicyGatewayExtensionIR {
	oidcDiscoverer := newOIDCProviderConfigDiscoverer(
		commoncol.GatewayExtensions.List,
		commoncol.KrtOpts.ToOptions("OIDCDiscoveryTrigger")...,
	)
	go oidcDiscoverer.run(ctx)

	return gatewayExtensionBuilder(ctx, commoncol, oidcDiscoverer)
}

// gatewayExtensionBuilder is split out of TranslateGatewayExtensionBuilder so that tests can
// supply a discoverer with shorter refresh intervals than the production defaults.
func gatewayExtensionBuilder(
	ctx context.Context,
	commoncol *collections.CommonCollections,
	oidcDiscoverer *oidcProviderConfigDiscoverer,
) func(krtctx krt.HandlerContext, gExt ir.GatewayExtension) *TrafficPolicyGatewayExtensionIR {
	return func(krtctx krt.HandlerContext, gExt ir.GatewayExtension) *TrafficPolicyGatewayExtensionIR {
		p := &TrafficPolicyGatewayExtensionIR{
			Name:             krt.Named{Name: gExt.Name, Namespace: gExt.Namespace}.ResourceName(),
			PrecedenceWeight: gExt.PrecedenceWeight,
		}

		switch {
		case gExt.ExtAuth != nil:
			if gExt.ExtAuth.GrpcService != nil {
				envoyGrpcService, err := ResolveExtGrpcService(krtctx, commoncol.BackendIndex, gExt.ObjectSource, gExt.ExtAuth.GrpcService)
				if err != nil {
					// TODO: should this be a warning, and set cluster to blackhole?
					p.Err = fmt.Errorf("failed to resolve ExtAuth gRPC backend: %w", err)
					return p
				}

				p.ExtAuth = &envoy_ext_authz_v3.ExtAuthz{
					Services: &envoy_ext_authz_v3.ExtAuthz_GrpcService{
						GrpcService: envoyGrpcService,
					},
					FilterEnabledMetadata: ExtAuthzEnabledMetadataMatcher,
					FailureModeAllow:      gExt.ExtAuth.FailOpen,
					ClearRouteCache:       gExt.ExtAuth.ClearRouteCache,
					StatusOnError:         &envoytypev3.HttpStatus{Code: envoytypev3.StatusCode(gExt.ExtAuth.StatusOnError)}, //nolint:gosec // G115: StatusOnError is HTTP status code, valid range fits in int32
				}
			} else if gExt.ExtAuth.HttpService != nil {
				envoyHttpService, err := ResolveExtHttpService(krtctx, commoncol.BackendIndex, gExt.ObjectSource, gExt.ExtAuth.HttpService)
				if err != nil {
					p.Err = fmt.Errorf("failed to resolve ExtAuth HTTP backend: %w", err)
					return p
				}

				p.ExtAuth = &envoy_ext_authz_v3.ExtAuthz{
					Services: &envoy_ext_authz_v3.ExtAuthz_HttpService{
						HttpService: envoyHttpService,
					},
					FilterEnabledMetadata: ExtAuthzEnabledMetadataMatcher,
					FailureModeAllow:      gExt.ExtAuth.FailOpen,
					ClearRouteCache:       gExt.ExtAuth.ClearRouteCache,
					StatusOnError:         &envoytypev3.HttpStatus{Code: envoytypev3.StatusCode(gExt.ExtAuth.StatusOnError)}, //nolint:gosec // G115: StatusOnError is HTTP status code, valid range fits in int32
				}
			} else {
				p.Err = errors.New("either grpcService or httpService must be configured for ExtAuth")
				return p
			}

			// Common configuration for both gRPC and HTTP
			// Emit filter state stats so ext-auth latency can be access-logged
			// via %FILTER_STATE(ext_auth/<ns>/<name>:FIELD:latency_us)%.
			p.ExtAuth.EmitFilterStateStats = true
			if gExt.ExtAuth.WithRequestBody != nil {
				p.ExtAuth.WithRequestBody = &envoy_ext_authz_v3.BufferSettings{
					MaxRequestBytes:     uint32(gExt.ExtAuth.WithRequestBody.MaxRequestBytes), // nolint:gosec // G115: kubebuilder validation ensures safe for uint32
					AllowPartialMessage: gExt.ExtAuth.WithRequestBody.AllowPartialMessage,
					PackAsBytes:         gExt.ExtAuth.WithRequestBody.PackAsBytes,
				}
			}
			if gExt.ExtAuth.StatPrefix != nil {
				p.ExtAuth.StatPrefix = *gExt.ExtAuth.StatPrefix
			}
			if len(gExt.ExtAuth.HeadersToForward) > 0 {
				p.ExtAuth.AllowedHeaders = buildStringListMatcher(gExt.ExtAuth.HeadersToForward)
			}
			p.ExtAuth.FilterEnabled = buildExtAuthFilterEnabled(p.Name, gExt.ExtAuth.PercentEnabled)

		case gExt.ExtProc != nil:
			envoyGrpcService, err := ResolveExtGrpcService(krtctx, commoncol.BackendIndex, gExt.ObjectSource, &gExt.ExtProc.GrpcService)
			if err != nil {
				p.Err = fmt.Errorf("failed to resolve ExtProc backend: %w", err)
				return p
			}
			p.ExtProc = buildCompositeExtProcFilter(*gExt.ExtProc, envoyGrpcService)
			p.FilterStage = gExt.ExtProc.FilterStage

		case gExt.RateLimit != nil:
			grpcService, err := ResolveExtGrpcService(krtctx, commoncol.BackendIndex, gExt.ObjectSource, &gExt.RateLimit.GrpcService)
			if err != nil {
				p.Err = fmt.Errorf("ratelimit: %w", err)
				return p
			}

			// Use the specialized function for rate limit service resolution
			rateLimitConfig := buildRateLimitFilter(p.Name, grpcService, gExt.RateLimit)

			p.RateLimit = rateLimitConfig
		case gExt.JWT != nil:
			jwtConfig, err := resolveJwtProviders(
				krtctx,
				commoncol.ConfigMaps.Collection(),
				commoncol.BackendIndex,
				gExt.ObjectSource,
				gExt.JWT,
			)
			if err != nil {
				p.Err = fmt.Errorf("jwt: %w", err)
				return p
			}
			p.Jwt = buildCompositeJwtFilter(jwtConfig)

		case gExt.OAuth2 != nil:
			out, err := buildOAuth2ProviderConfig(ctx, krtctx, &gExt, commoncol.BackendIndex, commoncol.Secrets, oidcDiscoverer)
			if err != nil {
				p.Err = fmt.Errorf("error building OAuth2 config: %w", err)
				return p
			}
			p.OAuth2 = out
		}
		return p
	}
}

func resolveJwtProviders(
	krtctx krt.HandlerContext,
	configMaps krt.Collection[*corev1.ConfigMap],
	backendResolver backendResolver,
	gwExtObj ir.ObjectSource,
	jwt *kgateway.JWT,
) (*envoyjwtauthnv3.JwtAuthentication, error) {
	uniqProviders := make(map[string]*envoyjwtauthnv3.JwtProvider)
	extNameNamespace := fmt.Sprintf("%s_%s", gwExtObj.Name, gwExtObj.Namespace)

	for _, provider := range jwt.Providers {
		providerNameForExt := ProviderName(extNameNamespace, provider.Name)
		jwtProvider, err := translateProvider(
			krtctx,
			provider.JWTProvider,
			configMaps,
			backendResolver,
			gwExtObj,
		)
		if err != nil {
			return nil, err
		}
		uniqProviders[providerNameForExt] = jwtProvider
	}

	requirementsName := extNameNamespace + "_requirements"
	requirements := make(map[string]*envoyjwtauthnv3.JwtRequirement)
	requirements[requirementsName] = buildJwtRequirementFromProviders(uniqProviders, jwt.ValidationMode)

	return &envoyjwtauthnv3.JwtAuthentication{
		RequirementMap: requirements,
		Providers:      uniqProviders,
	}, nil
}

func ResolveExtGrpcService(
	krtctx krt.HandlerContext,
	backends *krtcollections.BackendIndex,
	objectSource ir.ObjectSource,
	grpcService *kgateway.ExtGrpcService,
) (*envoycorev3.GrpcService, error) {
	// defensive checks, both of these fields are required
	if grpcService == nil {
		return nil, errors.New("grpcService not provided")
	}

	backendRef := grpcService.BackendRef.BackendObjectReference
	backend, err := backends.GetBackendFromRef(krtctx, objectSource, backendRef)
	if err != nil {
		return nil, err
	}

	var clusterName string
	if backend != nil {
		clusterName = backend.ClusterName()
	}
	if clusterName == "" {
		return nil, errors.New("backend not found")
	}
	var authority string
	if grpcService.Authority != nil {
		authority = *grpcService.Authority
	}

	envoyGrpcService := &envoycorev3.GrpcService{
		TargetSpecifier: &envoycorev3.GrpcService_EnvoyGrpc_{
			EnvoyGrpc: &envoycorev3.GrpcService_EnvoyGrpc{
				ClusterName: clusterName,
				Authority:   authority,
			},
		},
		RetryPolicy: buildExtSvcRetryPolicy(grpcService.Retry),
	}
	if grpcService.RequestTimeout != nil {
		envoyGrpcService.Timeout = durationpb.New(grpcService.RequestTimeout.Duration)
	}
	return envoyGrpcService, nil
}

func ResolveExtHttpService(
	krtctx krt.HandlerContext,
	backends *krtcollections.BackendIndex,
	objectSource ir.ObjectSource,
	httpService *kgateway.ExtHttpService,
) (*envoy_ext_authz_v3.HttpService, error) {
	if httpService == nil {
		return nil, errors.New("httpService not provided")
	}

	// Resolve backend
	backendRef := httpService.BackendRef.BackendObjectReference
	backend, err := backends.GetBackendFromRef(krtctx, objectSource, backendRef)
	if err != nil {
		return nil, err
	}

	var clusterName string
	if backend != nil {
		clusterName = backend.ClusterName()
	}
	if clusterName == "" {
		return nil, errors.New("backend not found")
	}

	// Build HTTP URI
	httpUri := &envoycorev3.HttpUri{
		Uri: clusterName,
		HttpUpstreamType: &envoycorev3.HttpUri_Cluster{
			Cluster: clusterName,
		},
	}

	if httpService.RequestTimeout != nil {
		httpUri.Timeout = durationpb.New(httpService.RequestTimeout.Duration)
	} else {
		httpUri.Timeout = durationpb.New(kgateway.HTTPDefaultTimeout)
	}

	envoyHttpService := &envoy_ext_authz_v3.HttpService{
		ServerUri:   httpUri,
		PathPrefix:  httpService.PathPrefix,
		RetryPolicy: buildExtSvcRetryPolicy(httpService.Retry),
	}

	// Configure authorization request
	if httpService.AuthorizationRequest != nil && len(httpService.AuthorizationRequest.HeadersToAdd) > 0 {
		headers := make([]*envoycorev3.HeaderValue, 0, len(httpService.AuthorizationRequest.HeadersToAdd))
		// Sorted so that TrafficPolicyGatewayExtensionIR.Equals is stable across recomputes.
		for _, k := range slices.Sorted(maps.Keys(httpService.AuthorizationRequest.HeadersToAdd)) {
			headers = append(headers, &envoycorev3.HeaderValue{
				Key:   k,
				Value: httpService.AuthorizationRequest.HeadersToAdd[k],
			})
		}
		envoyHttpService.AuthorizationRequest = &envoy_ext_authz_v3.AuthorizationRequest{
			HeadersToAdd: headers,
		}
	}

	// Configure authorization response
	if httpService.AuthorizationResponse != nil {
		ar := httpService.AuthorizationResponse
		if len(ar.HeadersToBackend) > 0 || len(ar.HeadersToClient) > 0 || len(ar.HeadersToClientOnSuccess) > 0 {
			envoyHttpService.AuthorizationResponse = &envoy_ext_authz_v3.AuthorizationResponse{
				AllowedUpstreamHeaders:        buildStringListMatcher(ar.HeadersToBackend),
				AllowedClientHeaders:          buildStringListMatcher(ar.HeadersToClient),
				AllowedClientHeadersOnSuccess: buildStringListMatcher(ar.HeadersToClientOnSuccess),
			}
		}
	}

	return envoyHttpService, nil
}

func buildExtSvcRetryPolicy(in *kgateway.ExtSvcRetryPolicy) *envoycorev3.RetryPolicy {
	if in == nil {
		return nil
	}

	p := &envoycorev3.RetryPolicy{
		NumRetries: wrapperspb.UInt32(uint32(in.Attempts)), //nolint: gosec // G115: kubebuilder validation ensures safe conversion
	}
	if in.Backoff != nil {
		p.RetryBackOff = &envoycorev3.BackoffStrategy{
			BaseInterval: durationpb.New(in.Backoff.BaseInterval.Duration),
		}
		if in.Backoff.MaxInterval != nil {
			p.RetryBackOff.MaxInterval = durationpb.New(in.Backoff.MaxInterval.Duration)
		}
	}
	return p
}

// buildStringListMatcher creates a ListStringMatcher from a list of header names
func buildStringListMatcher(headers []string) *envoymatcherv3.ListStringMatcher {
	if len(headers) == 0 {
		return nil
	}

	patterns := make([]*envoymatcherv3.StringMatcher, 0, len(headers))
	for _, header := range headers {
		patterns = append(patterns, &envoymatcherv3.StringMatcher{
			MatchPattern: &envoymatcherv3.StringMatcher_Exact{
				Exact: header,
			},
		})
	}

	return &envoymatcherv3.ListStringMatcher{
		Patterns: patterns,
	}
}

// FIXME: Should this live here instead of the global rate limit plugin?
// providerName is the unique (namespace/name) resource name of the owning GatewayExtension -
// unlike RateLimitProvider.Domain, it cannot collide across providers, so it is safe to use to
// scope the filter_enabled/filter_enforced runtime keys below.
func buildRateLimitFilter(providerName string, grpcService *envoycorev3.GrpcService, rateLimit *kgateway.RateLimitProvider) *ratev3.RateLimit {
	envoyRateLimit := &ratev3.RateLimit{
		Domain:          rateLimit.Domain,
		FailureModeDeny: !rateLimit.FailOpen,
		RateLimitService: &envoyratelimitv3.RateLimitServiceConfig{
			GrpcService:         grpcService,
			TransportApiVersion: envoycorev3.ApiVersion_V3,
		},
		EnableXRatelimitHeaders: convertXRL(rateLimit.XRateLimitHeaders),
	}

	// Set timeout (we expect it always to have a valid value or default due to CRD validation)
	envoyRateLimit.Timeout = durationpb.New(rateLimit.Timeout.Duration)

	// Only populate FilterEnabled/FilterEnforced when the user actually set the corresponding
	// percentage. Leaving them nil when unset preserves Envoy's own fallback behavior (consulting
	// the shared "ratelimit.http_filter_enabled"/"ratelimit.http_filter_enforcing" runtime keys),
	// so existing configs - and any operator relying on those global keys as a kill switch - are
	// unaffected. The runtime key is scoped by providerName rather than Domain so distinct
	// RateLimitProvider extensions in the same proxy can be toggled independently even if they
	// happen to share a domain.
	keyScope := strings.ReplaceAll(providerName, "/", ".")
	if percent := toFractionalPercent(rateLimit.PercentEnabled); percent != nil {
		envoyRateLimit.FilterEnabled = &envoycorev3.RuntimeFractionalPercent{
			RuntimeKey:   fmt.Sprintf("ratelimit.%s.filter_enabled", keyScope),
			DefaultValue: percent,
		}
	}
	if percent := toFractionalPercent(rateLimit.PercentEnforced); percent != nil {
		envoyRateLimit.FilterEnforced = &envoycorev3.RuntimeFractionalPercent{
			RuntimeKey:   fmt.Sprintf("ratelimit.%s.filter_enforced", keyScope),
			DefaultValue: percent,
		}
	}

	return envoyRateLimit
}

// buildExtAuthFilterEnabled returns the ext_authz FilterEnabled setting for the given
// GatewayExtension, or nil when percentEnabled is unset so Envoy keeps its default of always
// calling the auth service. The runtime key is scoped by providerName (the GatewayExtension's
// namespace/name) so distinct ExtAuth providers in the same proxy can be tuned independently.
//
// Envoy evaluates FilterEnabled and FilterEnabledMetadata together (both must allow the request),
// so the existing FilterEnabledMetadata used by extAuth.disable is unaffected. DenyAtDisable is
// intentionally left unset: setting it would make Envoy deny requests whenever the filter is
// disabled, which would break extAuth.disable since it relies on FilterEnabledMetadata.
func buildExtAuthFilterEnabled(providerName string, percentEnabled *int32) *envoycorev3.RuntimeFractionalPercent {
	percent := toFractionalPercent(percentEnabled)
	if percent == nil {
		return nil
	}
	return &envoycorev3.RuntimeFractionalPercent{
		RuntimeKey:   fmt.Sprintf("ext_authz.%s.filter_enabled", strings.ReplaceAll(providerName, "/", ".")),
		DefaultValue: percent,
	}
}

func convertXRL(in kgateway.XRateLimitHeadersStandard) ratev3.RateLimit_XRateLimitHeadersRFCVersion {
	switch in {
	case kgateway.XRateLimitHeaderDraftV03:
		return ratev3.RateLimit_DRAFT_VERSION_03
	case kgateway.XRateLimitHeaderOff:
		return ratev3.RateLimit_OFF
	default:
		return ratev3.RateLimit_OFF
	}
}

func convertRCA(in kgateway.ExtProcRouteCacheAction) envoyextprocv3.ExternalProcessor_RouteCacheAction {
	switch in {
	case kgateway.RouteCacheActionClear:
		return envoyextprocv3.ExternalProcessor_CLEAR
	case kgateway.RouteCacheActionRetain:
		return envoyextprocv3.ExternalProcessor_RETAIN
	case kgateway.RouteCacheActionFromResponse:
		return envoyextprocv3.ExternalProcessor_DEFAULT
	default:
		return envoyextprocv3.ExternalProcessor_DEFAULT
	}
}

// buildCompositeExtProcFilter builds a composite filter for external processing so that
// the filter can be conditionally disabled with the global_disable/ext_proc filter is enabled
func buildCompositeExtProcFilter(in kgateway.ExtProcProvider, envoyGrpcService *envoycorev3.GrpcService) *envoymatchingv3.ExtensionWithMatcher {
	filter := &envoyextprocv3.ExternalProcessor{
		GrpcService:       envoyGrpcService,
		FailureModeAllow:  in.FailOpen,
		RouteCacheAction:  convertRCA(in.RouteCacheAction),
		AllowModeOverride: in.AllowProcessingModeOverride,
	}
	if mode := toEnvoyProcessingMode(in.ProcessingMode); mode != nil {
		filter.ProcessingMode = mode
	}
	for _, m := range in.AllowedProcessingModeOverrides {
		if mode := toEnvoyProcessingMode(m); mode != nil {
			filter.AllowedOverrideModes = append(filter.AllowedOverrideModes, mode)
		}
	}
	if in.MessageTimeout != nil {
		filter.MessageTimeout = durationpb.New(in.MessageTimeout.Duration)
	}
	if in.MaxMessageTimeout != nil {
		filter.MaxMessageTimeout = durationpb.New(in.MaxMessageTimeout.Duration)
	}
	if in.StatPrefix != nil {
		filter.StatPrefix = *in.StatPrefix
	}
	if in.MetadataOptions != nil {
		filter.MetadataOptions = &envoyextprocv3.MetadataOptions{}
		if in.MetadataOptions.Forwarding != nil {
			filter.MetadataOptions.ForwardingNamespaces = &envoyextprocv3.MetadataOptions_MetadataNamespaces{
				Typed:   in.MetadataOptions.Forwarding.Typed,
				Untyped: in.MetadataOptions.Forwarding.Untyped,
			}
		}
	}
	if len(in.RequestAttributes) > 0 {
		filter.RequestAttributes = in.RequestAttributes
	}
	return buildCompositeFilter(
		"composite_ext_proc",
		extProcGlobalDisableFilterMetadataNamespace,
		&envoycorev3.TypedExtensionConfig{
			Name:        "envoy.filters.http.ext_proc",
			TypedConfig: utils.MustMessageToAny(filter),
		},
	)
}

func buildCompositeJwtFilter(jwtConfig *envoyjwtauthnv3.JwtAuthentication) *envoymatchingv3.ExtensionWithMatcher {
	if jwtConfig == nil {
		return nil
	}

	return buildCompositeFilter(
		"composite_jwt",
		jwtGlobalDisableFilterMetadataNamespace,
		&envoycorev3.TypedExtensionConfig{
			Name:        "envoy.filters.http.jwt_authn",
			TypedConfig: utils.MustMessageToAny(jwtConfig),
		},
	)
}

// buildCompositeFilter creates an Envoy ExtensionWithMatcher that wraps a filter with conditional execution
// based on dynamic metadata. The composite filter checks the metadataNamespace for a disable flag, and only
// executes the wrapped filter (filterTypedConfig) when it is not disabled. This enables route-level or
// HTTPRoute-level disabling of filters (e.g., JWT authentication, ext_proc) that are configured at the
// gateway level. Returns nil if filterTypedConfig is nil.
func buildCompositeFilter(
	compositeName string,
	metadataNamespace string,
	filterTypedConfig *envoycorev3.TypedExtensionConfig,
) *envoymatchingv3.ExtensionWithMatcher {
	if filterTypedConfig == nil {
		return nil
	}

	return &envoymatchingv3.ExtensionWithMatcher{
		ExtensionConfig: &envoycorev3.TypedExtensionConfig{
			Name:        compositeName,
			TypedConfig: utils.MustMessageToAny(&envoycompositev3.Composite{}),
		},
		XdsMatcher: &xdsmatcherv3.Matcher{
			MatcherType: &xdsmatcherv3.Matcher_MatcherList_{
				MatcherList: &xdsmatcherv3.Matcher_MatcherList{
					Matchers: []*xdsmatcherv3.Matcher_MatcherList_FieldMatcher{
						{
							Predicate: &xdsmatcherv3.Matcher_MatcherList_Predicate{
								MatchType: &xdsmatcherv3.Matcher_MatcherList_Predicate_SinglePredicate_{
									SinglePredicate: &xdsmatcherv3.Matcher_MatcherList_Predicate_SinglePredicate{
										Input: &xdscorev3.TypedExtensionConfig{
											Name: globalFilterDisableMetadataKey,
											TypedConfig: utils.MustMessageToAny(&envoynetworkv3.DynamicMetadataInput{
												Filter: metadataNamespace,
												Path: []*envoynetworkv3.DynamicMetadataInput_PathSegment{
													{
														Segment: &envoynetworkv3.DynamicMetadataInput_PathSegment_Key{
															Key: globalFilterDisableMetadataKey,
														},
													},
												},
											}),
										},
										// This matcher succeeds when disable=true is not found in the dynamic metadata
										// for the metadataNamespace
										Matcher: &xdsmatcherv3.Matcher_MatcherList_Predicate_SinglePredicate_CustomMatch{
											CustomMatch: &xdscorev3.TypedExtensionConfig{
												Name: "envoy.matching.matchers.metadata_matcher",
												TypedConfig: utils.MustMessageToAny(&envoymetadatav3.Metadata{
													Value: &envoymatcherv3.ValueMatcher{
														MatchPattern: &envoymatcherv3.ValueMatcher_BoolMatch{
															BoolMatch: true,
														},
													},
													Invert: true,
												}),
											},
										},
									},
								},
							},
							OnMatch: &xdsmatcherv3.Matcher_OnMatch{
								OnMatch: &xdsmatcherv3.Matcher_OnMatch_Action{
									Action: &xdscorev3.TypedExtensionConfig{
										Name: "composite-action",
										TypedConfig: utils.MustMessageToAny(&envoycompositev3.ExecuteFilterAction{
											TypedConfig: filterTypedConfig,
										}),
									},
								},
							},
						},
					},
				},
			},
		},
	}
}
