package trafficpolicy

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	"github.com/go-jose/go-jose/v4"
	"github.com/golang/protobuf/ptypes/empty"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/pluginutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/filters"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/cmputils"
)

const (
	// PayloadInMetadata is the dynamic metadata key, under the
	// `envoy.filters.http.jwt_authn` namespace, that the JWT filter writes a verified
	// token's payload to.
	PayloadInMetadata = "payload"
	// FailedStatusInMetadata is the dynamic metadata key, under the same namespace, that
	// the filter writes the verification failure `{code, message}` to. It is set on every
	// provider so that rejections (and, in AllowMissingOrFailed mode, would-be rejections) are visible
	// in access logs.
	FailedStatusInMetadata = "failed_status"

	jwtFilterNamePrefix                     = "jwt"
	jwtConfigMapKey                         = "jwks"
	jwtGlobalDisableFilterName              = "global_disable/jwt"
	jwtGlobalDisableFilterMetadataNamespace = "dev.kgateway.disable_jwt"
	remoteJWKSTimeoutSecs                   = 5

	JwtEnabledFilterName = "jwt_enabled"
)

type jwtIr struct {
	perProviderConfig   []*perProviderJwtConfig
	disableAllProviders bool
}

type perProviderJwtConfig struct {
	provider       *TrafficPolicyGatewayExtensionIR
	perRouteConfig *jwtauthnv3.PerRouteConfig
}

var _ PolicySubIR = &jwtIr{}

func (j *jwtIr) Equals(other PolicySubIR) bool {
	otherJwt, ok := other.(*jwtIr)
	if !ok {
		return false
	}
	if j == nil || otherJwt == nil {
		return j == nil && otherJwt == nil
	}

	if j.disableAllProviders != otherJwt.disableAllProviders {
		return false
	}

	return slices.EqualFunc(j.perProviderConfig, otherJwt.perProviderConfig, func(a, b *perProviderJwtConfig) bool {
		return proto.Equal(a.perRouteConfig, b.perRouteConfig) &&
			cmputils.CompareWithNils(a.provider, b.provider, func(a, b *TrafficPolicyGatewayExtensionIR) bool {
				return a.Equals(*b)
			})
	})
}

// handleJwt configures the filter JwtAuthentication and per-route JWT configuration for a specific route
func (p *trafficPolicyPluginGwPass) handleJwt(fcn string, pCtxTypedFilterConfig *ir.TypedFilterConfigMap, jwtIr *jwtIr) {
	if jwtIr == nil {
		return
	}

	if jwtIr.disableAllProviders {
		pCtxTypedFilterConfig.AddTypedConfig(jwtGlobalDisableFilterName, EnableFilterPerRoute())
		// Explicitly set the JwtEnabledFilterName to a blank transformation.
		// This ensures that the metadata is not set if auth is not configured on the route
		AddBlankTransformationIfNeeded(pCtxTypedFilterConfig, JwtEnabledFilterName, p.enableAuthMetadata)
		return
	}

	for _, cfg := range jwtIr.perProviderConfig {
		providerName := providerName(cfg.provider)
		jwtName := jwtFilterName(providerName)
		pCtxTypedFilterConfig.AddTypedConfig(jwtName, cfg.perRouteConfig)
		p.jwtPerProvider.Add(fcn, providerName, cfg.provider, filters.DuringStage(filters.AuthNStage))
	}

	if len(jwtIr.perProviderConfig) > 0 {
		// Set the AuthSucceeded metadata field to indicate that the request has successfully been authed
		AddAuthMetadataIfNeeded(pCtxTypedFilterConfig, JwtEnabledFilterName, p.enableAuthMetadata)
	}
}

func translatePerRouteConfig(requirementsName string) *jwtauthnv3.PerRouteConfig {
	perRouteConfig := &jwtauthnv3.PerRouteConfig{
		RequirementSpecifier: &jwtauthnv3.PerRouteConfig_RequirementName{
			RequirementName: requirementsName,
		},
	}
	return perRouteConfig
}

// constructJwt translates the jwt spec into an envoy jwt policy and stores it in the traffic policy IR
func constructJwt(
	krtctx krt.HandlerContext,
	in *kgateway.TrafficPolicy,
	out *trafficPolicySpecIr,
	fetchGatewayExtension FetchGatewayExtensionFunc,
) error {
	spec := in.Spec.JWTAuth
	if spec == nil {
		return nil
	}

	if spec.Disable != nil {
		out.jwt = &jwtIr{
			disableAllProviders: true,
		}
		return nil
	}

	if spec.ExtensionRef == nil {
		// shouldn't happen due to CRD validation
		return errors.New("jwt: extensionRef is required if disable is not set")
	}
	provider, err := fetchGatewayExtension(krtctx, *spec.ExtensionRef, in.GetNamespace())
	if err != nil {
		return fmt.Errorf("jwt: %w", err)
	}
	if provider.Jwt == nil {
		return pluginutils.ErrInvalidExtensionType(kgateway.GatewayExtensionTypeJWT)
	}

	extNamespace := ptr.Deref(spec.ExtensionRef.Namespace, "")
	if extNamespace == "" {
		extNamespace = gwv1.Namespace(in.Namespace)
	}

	requirementsName := fmt.Sprintf("%s_%s_requirements", spec.ExtensionRef.Name, extNamespace)
	perRouteConfig := translatePerRouteConfig(requirementsName)

	out.jwt = &jwtIr{
		perProviderConfig: []*perProviderJwtConfig{
			{
				provider:       provider,
				perRouteConfig: perRouteConfig,
			},
		},
	}
	return nil
}

// Validate performs validation on the jwt component.
func (j *jwtIr) Validate() error {
	return j.validate()
}

func (j *jwtIr) validate() error {
	if j == nil {
		return nil
	}

	var errs []error

	for _, cfg := range j.perProviderConfig {
		if cfg == nil {
			continue
		}
		if cfg.provider != nil {
			if err := cfg.provider.Validate(); err != nil {
				errs = append(errs, err)
			}
		}
		if cfg.perRouteConfig != nil {
			if err := cfg.perRouteConfig.Validate(); err != nil {
				errs = append(errs, err)
			}
		}
	}

	return errors.Join(errs...)
}

func ProviderName(resourceName, providerName string) string {
	return fmt.Sprintf("%s_%s", resourceName, providerName)
}

func translateProvider(
	krtctx krt.HandlerContext,
	provider kgateway.JWTProvider,
	configMaps krt.Collection[*corev1.ConfigMap],
	resolver backendResolver,
	gwExtObj ir.ObjectSource,
) (*jwtauthnv3.JwtProvider, error) {
	claimToHeaders := translateJWTClaimsToHeaders(provider.ClaimsToHeaders)
	var shouldForward bool
	if provider.ForwardToken != nil && *provider.ForwardToken {
		shouldForward = true
	}
	jwtProvider := &jwtauthnv3.JwtProvider{
		Issuer:                 provider.Issuer,
		Audiences:              provider.Audiences,
		PayloadInMetadata:      PayloadInMetadata,
		FailedStatusInMetadata: FailedStatusInMetadata,
		ClaimToHeaders:         claimToHeaders,
		Forward:                shouldForward,
		// TODO(npolshak): Do we want to set NormalizePayload  to support https://datatracker.ietf.org/doc/html/rfc8693#name-scope-scopes-claim
	}
	if len(claimToHeaders) > 0 {
		jwtProvider.ClearRouteCache = true
	}
	if provider.ClockSkew != nil {
		// Envoy only accepts whole seconds here; the CRD validation rejects sub-second
		// durations and anything above 87600h, so this conversion cannot overflow or truncate.
		jwtProvider.ClockSkewSeconds = uint32(provider.ClockSkew.Duration.Seconds()) //nolint:gosec // G115: bounded by kubebuilder validation
	}
	if provider.Cache != nil {
		jwtProvider.JwtCacheConfig = &jwtauthnv3.JwtCacheConfig{}
		if provider.Cache.Size != nil {
			jwtProvider.JwtCacheConfig.JwtCacheSize = *provider.Cache.Size
		}
		if provider.Cache.MaxTokenSize != nil {
			jwtProvider.JwtCacheConfig.JwtMaxTokenSize = *provider.Cache.MaxTokenSize
		}
	}
	translateTokenSource(provider, jwtProvider)
	err := translateJwks(krtctx, provider.JWKS, jwtProvider, configMaps, resolver, gwExtObj)
	if err != nil {
		return nil, err
	}
	return jwtProvider, nil
}

func translateJWTClaimsToHeaders(claimsToHeaders []kgateway.JWTClaimToHeader) []*jwtauthnv3.JwtClaimToHeader {
	var claimToHeaders []*jwtauthnv3.JwtClaimToHeader
	for _, claim := range claimsToHeaders {
		claimToHeaders = append(claimToHeaders, &jwtauthnv3.JwtClaimToHeader{
			ClaimName:  claim.Name,
			HeaderName: claim.Header,
		})
	}
	return claimToHeaders
}

func translateTokenSource(provider kgateway.JWTProvider, out *jwtauthnv3.JwtProvider) {
	if provider.TokenSource == nil {
		return
	}
	if headerSource := provider.TokenSource.HeaderSource; headerSource != nil {
		var prefix string
		if headerSource.Prefix != nil {
			prefix = *headerSource.Prefix
		}
		out.FromHeaders = []*jwtauthnv3.JwtHeader{
			{
				Name:        headerSource.Header,
				ValuePrefix: prefix,
			},
		}
	}
	if queryParams := provider.TokenSource.QueryParameter; queryParams != nil {
		out.FromParams = []string{*queryParams}
	}
}

type backendResolver interface {
	GetBackendFromRef(krt.HandlerContext, ir.ObjectSource, gwv1.BackendObjectReference) (*ir.BackendObjectIR, error)
}

func translateJwks(
	krtctx krt.HandlerContext,
	jwkConfig kgateway.JWKS,
	out *jwtauthnv3.JwtProvider,
	configMaps krt.Collection[*corev1.ConfigMap],
	resolver backendResolver,
	gwExtObj ir.ObjectSource,
) error {
	switch {
	case jwkConfig.LocalJWKS != nil:
		switch {
		case jwkConfig.LocalJWKS.Inline != nil:
			jwkSource, err := translateJwksInline(*jwkConfig.LocalJWKS.Inline)
			if err != nil {
				return err
			}
			out.JwksSourceSpecifier = jwkSource
		case jwkConfig.LocalJWKS.ConfigMapRef != nil:
			cm, err := GetConfigMap(krtctx, configMaps, jwkConfig.LocalJWKS.ConfigMapRef.Name, gwExtObj.Namespace)
			if err != nil {
				return fmt.Errorf("failed to find configmap %s: %w", jwkConfig.LocalJWKS.ConfigMapRef.Name, err)
			}
			jwkSource, err := translateJwksConfigMap(cm)
			if err != nil {
				return err
			}
			out.JwksSourceSpecifier = jwkSource
		}
	case jwkConfig.RemoteJWKS != nil:
		remote := jwkConfig.RemoteJWKS
		backend, err := resolver.GetBackendFromRef(krtctx, gwExtObj, remote.BackendRef)
		if err != nil {
			return fmt.Errorf("remote jwks: unresolved backend ref: %w", err)
		}

		out.JwksSourceSpecifier = translateRemoteJwks(
			remote.URL, backend.ClusterName(),
			remote.Timeout, remote.CacheDuration, remote.AsyncFetch, remote.RetryPolicy,
		)
	}
	return nil
}

// translateRemoteJwks builds the Envoy remote JWKS source shared by JWT providers and OAuth2 JWT parsing.
// Unset options keep the defaults: a 5s fetch timeout and Envoy's defaults for everything else.
func translateRemoteJwks(
	uri, cluster string,
	timeout, cacheDuration *metav1.Duration,
	asyncFetch *kgateway.JWKSAsyncFetch,
	retryPolicy *kgateway.JWKSRetryPolicy,
) *jwtauthnv3.JwtProvider_RemoteJwks {
	fetchTimeout := &durationpb.Duration{Seconds: remoteJWKSTimeoutSecs}
	if timeout != nil {
		fetchTimeout = durationpb.New(timeout.Duration)
	}

	out := &jwtauthnv3.JwtProvider_RemoteJwks{
		RemoteJwks: &jwtauthnv3.RemoteJwks{
			HttpUri: &envoycorev3.HttpUri{
				Timeout: fetchTimeout,
				Uri:     uri,
				HttpUpstreamType: &envoycorev3.HttpUri_Cluster{
					Cluster: cluster,
				},
			},
		},
	}
	if cacheDuration != nil {
		out.RemoteJwks.CacheDuration = durationpb.New(cacheDuration.Duration)
	}
	if asyncFetch != nil {
		out.RemoteJwks.AsyncFetch = translateJwksAsyncFetch(asyncFetch)
	}
	if retryPolicy != nil {
		out.RemoteJwks.RetryPolicy = translateJwksRetryPolicy(retryPolicy)
	}
	return out
}

func translateJwksAsyncFetch(in *kgateway.JWKSAsyncFetch) *jwtauthnv3.JwksAsyncFetch {
	asyncFetch := &jwtauthnv3.JwksAsyncFetch{
		FastListener: ptr.Deref(in.FastListener, false),
	}
	if in.FailedRefetchDuration != nil {
		asyncFetch.FailedRefetchDuration = durationpb.New(in.FailedRefetchDuration.Duration)
	}
	return asyncFetch
}

func translateJwksRetryPolicy(in *kgateway.JWKSRetryPolicy) *envoycorev3.RetryPolicy {
	retryPolicy := &envoycorev3.RetryPolicy{}
	if in.NumRetries != nil {
		retryPolicy.NumRetries = wrapperspb.UInt32(uint32(*in.NumRetries)) //nolint:gosec // G115: kubebuilder validation ensures NumRetries is >= 1
	}
	if in.BackOff != nil {
		retryPolicy.RetryBackOff = &envoycorev3.BackoffStrategy{
			BaseInterval: durationpb.New(in.BackOff.BaseInterval.Duration),
		}
		if in.BackOff.MaxInterval != nil {
			retryPolicy.RetryBackOff.MaxInterval = durationpb.New(in.BackOff.MaxInterval.Duration)
		}
	}
	return retryPolicy
}

func translateJwksConfigMap(cm *corev1.ConfigMap) (*jwtauthnv3.JwtProvider_LocalJwks, error) {
	data := cm.Data[jwtConfigMapKey]
	if data == "" {
		return nil, fmt.Errorf("configmap key '%s' not found", jwtConfigMapKey)
	}
	return translateJwksInline(data)
}

func translateJwksInline(inlineKey string) (*jwtauthnv3.JwtProvider_LocalJwks, error) {
	keyset, err := TranslateKey(inlineKey)
	if err != nil {
		return nil, fmt.Errorf("failed to parse inline jwks: %w", err)
	}

	keysetJson, err := json.Marshal(keyset)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize inline jwks: %w", err)
	}

	return &jwtauthnv3.JwtProvider_LocalJwks{
		LocalJwks: &envoycorev3.DataSource{
			Specifier: &envoycorev3.DataSource_InlineString{
				InlineString: string(keysetJson),
			},
		},
	}, nil
}

func TranslateKey(key string) (*jose.JSONWebKeySet, error) {
	// A local key can be a PEM public key, a JWKS, or an individual JWK.
	ks, pemErr := parsePem(key)
	if pemErr == nil {
		return ks, nil
	}

	ks, err := parseKeySet(key)
	if err != nil {
		return nil, fmt.Errorf("cannot parse local jwks: JWKS %w", err)
	}
	if ks != nil {
		return ks, nil
	}

	ks, err = parseKey(key)
	if err != nil {
		return nil, fmt.Errorf("cannot parse local jwks: %w", errors.Join(
			fmt.Errorf("PEM %w", pemErr),
			fmt.Errorf("JWK %w", err),
		))
	}
	return ks, nil
}

func parseKeySet(key string) (*jose.JSONWebKeySet, error) {
	var input struct {
		Keys json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal([]byte(key), &input); err != nil {
		return nil, err
	}
	if input.Keys == nil {
		// Only objects without a keys member may fall back to single-JWK parsing.
		return nil, nil
	}

	var rawKeys []json.RawMessage
	if err := json.Unmarshal(input.Keys, &rawKeys); err != nil {
		return nil, fmt.Errorf("invalid keys array: %w", err)
	}

	var keyset jose.JSONWebKeySet
	for i, raw := range rawKeys {
		var jwk jose.JSONWebKey
		if err := json.Unmarshal(raw, &jwk); err != nil {
			if errors.Is(err, jose.ErrUnsupportedKeyType) || isUnsupportedJWKCurve(raw, err) {
				logger.Warn("skipping unsupported key in local JWKS", "entry", i+1)
				continue
			}
			return nil, fmt.Errorf("invalid key at entry %d: %w", i+1, err)
		}
		keyset.Keys = append(keyset.Keys, jwk)
	}
	if len(keyset.Keys) == 0 {
		return nil, errors.New("no supported keys in set")
	}
	return &keyset, nil
}

func isUnsupportedJWKCurve(raw json.RawMessage, err error) bool {
	var key struct {
		Type  string `json:"kty"`
		Curve string `json:"crv"`
		X     string `json:"x"`
		Y     string `json:"y"`
	}
	if json.Unmarshal(raw, &key) != nil || key.Type != "EC" || key.Curve == "" || key.X == "" || key.Y == "" {
		return false
	}
	// go-jose v4 has no sentinel for unsupported EC curves. Match its exact
	// error so malformed keys and other validation errors still propagate.
	return err.Error() == fmt.Sprintf("go-jose/go-jose: unsupported elliptic curve '%s'", key.Curve)
}

func parseKey(key string) (*jose.JSONWebKeySet, error) {
	var jwk jose.JSONWebKey
	err := json.Unmarshal([]byte(key), &jwk)
	return &jose.JSONWebKeySet{
		Keys: []jose.JSONWebKey{jwk},
	}, err
}

func parsePem(key string) (*jose.JSONWebKeySet, error) {
	block, _ := pem.Decode([]byte(key))
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	var err error
	var publicKey any
	publicKey, err = x509.ParsePKCS1PublicKey(block.Bytes)
	if err != nil {
		publicKey, err = x509.ParsePKIXPublicKey(block.Bytes) // Parses both RS256 and PS256
		if err != nil {
			return nil, err
		}
	}

	alg := ""
	switch publicKey.(type) {
	// RS256 implied for hash
	case *rsa.PublicKey:
		alg = "RS256"

	case *ecdsa.PublicKey:
		alg = "ES256"

	case ed25519.PublicKey:
		alg = "EdDSA"

	default:
		// HS256 is not supported as this is only used by HMAC, which doesn't use public keys
		return nil, errors.New("unsupported public key. only RSA, ECDSA, and Ed25519 public keys are supported in PEM format")
	}

	jwk := jose.JSONWebKey{
		Key:       publicKey,
		Algorithm: alg,
		Use:       "sig",
	}
	keySet := &jose.JSONWebKeySet{
		Keys: []jose.JSONWebKey{jwk},
	}
	return keySet, nil
}

func buildJwtRequirementFromProviders(
	providersMap map[string]*jwtauthnv3.JwtProvider,
	validationMode *kgateway.ValidationMode,
) *jwtauthnv3.JwtRequirement {
	var reqs []*jwtauthnv3.JwtRequirement
	for providerName := range providersMap {
		reqs = append(reqs, &jwtauthnv3.JwtRequirement{
			RequiresType: &jwtauthnv3.JwtRequirement_ProviderName{
				ProviderName: providerName,
			},
		})
	}

	// sort for idempotency
	slices.SortFunc(reqs, func(a, b *jwtauthnv3.JwtRequirement) int {
		return cmp.Compare(a.GetProviderName(), b.GetProviderName())
	})

	var jwtReqs *jwtauthnv3.JwtRequirement
	// if there is only one requirement, return it directly
	if len(reqs) == 1 {
		jwtReqs = reqs[0]
	} else {
		// if there are multiple requirements, return a RequiresAny requirement. Requires Any will OR the requirements
		jwtReqs = &jwtauthnv3.JwtRequirement{
			RequiresType: &jwtauthnv3.JwtRequirement_RequiresAny{
				RequiresAny: &jwtauthnv3.JwtRequirementOrList{
					Requirements: reqs,
				},
			},
		}
	}

	var nonStrictReq *jwtauthnv3.JwtRequirement
	if validationMode != nil {
		switch *validationMode {
		case kgateway.ValidationModeAllowMissing:
			// satisfied when no JWT is present, but a present-and-invalid JWT still fails
			nonStrictReq = &jwtauthnv3.JwtRequirement{
				RequiresType: &jwtauthnv3.JwtRequirement_AllowMissing{
					AllowMissing: &empty.Empty{},
				},
			}
		case kgateway.ValidationModeAllowMissingOrFailed:
			// always satisfied, whether the JWT is missing or fails verification
			nonStrictReq = &jwtauthnv3.JwtRequirement{
				RequiresType: &jwtauthnv3.JwtRequirement_AllowMissingOrFailed{
					AllowMissingOrFailed: &empty.Empty{},
				},
			}
		}
	}
	if nonStrictReq != nil {
		jwtReqs = &jwtauthnv3.JwtRequirement{
			RequiresType: &jwtauthnv3.JwtRequirement_RequiresAny{
				RequiresAny: &jwtauthnv3.JwtRequirementOrList{
					Requirements: []*jwtauthnv3.JwtRequirement{
						jwtReqs,
						nonStrictReq,
					},
				},
			},
		}
	}
	return jwtReqs
}

func GetConfigMap(krtctx krt.HandlerContext, configMaps krt.Collection[*corev1.ConfigMap], cmName, ns string) (*corev1.ConfigMap, error) {
	if configMaps == nil {
		return nil, errors.New("configmaps collection not available")
	}
	obj := krt.FetchOne(krtctx, configMaps, krt.FilterObjectName(types.NamespacedName{Namespace: ns, Name: cmName}))
	if obj == nil {
		return nil, &krtcollections.NotFoundError{NotFoundObj: ir.ObjectSource{Group: "", Kind: "ConfigMap", Namespace: ns, Name: cmName}}
	}
	return *obj, nil
}

func jwtFilterName(name string) string {
	if name == "" {
		return jwtFilterNamePrefix
	}
	return fmt.Sprintf("%s/%s", jwtFilterNamePrefix, name)
}
