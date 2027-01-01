package kgateway

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
)

// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=trafficpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=trafficpolicies/status,verbs=get;update;patch

// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Accepted')].status",description="Traffic policy acceptance status"
// +kubebuilder:printcolumn:name="Attached",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Attached')].status",description="Traffic policy attachment status"

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={app=kgateway,app.kubernetes.io/name=kgateway}
// +kubebuilder:resource:categories=kgateway
// +kubebuilder:subresource:status
// +kubebuilder:metadata:labels="gateway.networking.k8s.io/policy=Direct"
type TrafficPolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec TrafficPolicySpec `json:"spec"`
	// +optional
	Status gwv1.PolicyStatus `json:"status,omitempty"`
	// TODO: embed this into a typed Status field when
	// https://github.com/kubernetes/kubernetes/issues/131533 is resolved
}

// +kubebuilder:object:root=true
type TrafficPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TrafficPolicy `json:"items"`
}

// TrafficPolicySpec defines the desired state of a traffic policy.
// +kubebuilder:validation:XValidation:rule="!has(self.autoHostRewrite) || ((!has(self.targetRefs) || self.targetRefs.all(r, r.kind == 'HTTPRoute')) && (!has(self.targetSelectors) || self.targetSelectors.all(r, r.kind == 'HTTPRoute')))",message="autoHostRewrite can only be used when targeting HTTPRoute resources"
// +kubebuilder:validation:XValidation:rule="!has(self.urlRewrite) || ((!has(self.targetRefs) || self.targetRefs.all(r, r.kind == 'HTTPRoute')) && (!has(self.targetSelectors) || self.targetSelectors.all(r, r.kind == 'HTTPRoute')))",message="urlRewrite can only be used when targeting HTTPRoute resources"
// +kubebuilder:validation:XValidation:rule="!has(self.tracing) || ((!has(self.targetRefs) || self.targetRefs.all(r, r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute')) && (!has(self.targetSelectors) || self.targetSelectors.all(r, r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute')))",message="tracing can only be used when targeting HTTPRoute or GRPCRoute resources"
// +kubebuilder:validation:XValidation:rule="!has(self.statPrefix) || ((!has(self.targetRefs) || self.targetRefs.all(r, r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute')) && (!has(self.targetSelectors) || self.targetSelectors.all(r, r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute')))",message="statPrefix can only be used when targeting HTTPRoute or GRPCRoute resources"
// +kubebuilder:validation:XValidation:rule="!has(self.httpUpgrade) || ((!has(self.targetRefs) || self.targetRefs.all(r, r.kind == 'Gateway' || r.kind == 'HTTPRoute' || r.kind.endsWith('ListenerSet'))) && (!has(self.targetSelectors) || self.targetSelectors.all(r, r.kind == 'Gateway' || r.kind == 'HTTPRoute' || r.kind.endsWith('ListenerSet'))))",message="httpUpgrade can only be used when targeting Gateway, HTTPRoute, or ListenerSet resources"
// +kubebuilder:validation:XValidation:rule="!has(self.httpUpgrade) || self.httpUpgrade.all(x, self.httpUpgrade.exists_one(y, y.type.lowerAscii() == x.type.lowerAscii()))",message="httpUpgrade types must be unique ignoring ASCII case"
// +kubebuilder:validation:XValidation:rule="!(has(self.retry) && has(self.retry.perTryTimeout) && has(self.timeouts) && has(self.timeouts.request) && duration(self.timeouts.request) != duration('0s') && duration(self.retry.perTryTimeout) > duration(self.timeouts.request))",message="retry.perTryTimeout cannot be longer than timeouts.request unless timeouts.request is 0s"
// +kubebuilder:validation:XValidation:rule="!has(self.buffer) || has(self.buffer.disable) || !has(self.httpUpgrade) || self.httpUpgrade.size() == 0",message="buffer cannot be used together with httpUpgrade unless buffering is disabled"
type TrafficPolicySpec struct {
	// TargetRefs specifies the target resources by reference to attach the policy to.
	// +optional
	//
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(r, (r.kind == 'Gateway' || r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute' || r.kind.endsWith('ListenerSet')))",message="targetRefs may only reference Gateway, HTTPRoute, GRPCRoute, or ListenerSet resources"
	TargetRefs []shared.LocalPolicyTargetReferenceWithSectionName `json:"targetRefs,omitempty"`

	// TargetSelectors specifies the target selectors to select resources to attach the policy to.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.all(r, (r.kind == 'Gateway' || r.kind == 'HTTPRoute' || r.kind == 'GRPCRoute' || r.kind.endsWith('ListenerSet')))",message="targetSelectors may only reference Gateway, HTTPRoute, GRPCRoute, or ListenerSet resources"
	TargetSelectors []shared.LocalPolicyTargetSelectorWithSectionName `json:"targetSelectors,omitempty"`

	// Transformation is used to mutate and transform requests and responses
	// before forwarding them to the destination.
	// +optional
	Transformation *TransformationPolicy `json:"transformation,omitempty"`

	// ExtProc specifies the external processing configuration for the policy.
	// +optional
	ExtProc *ExtProcPolicy `json:"extProc,omitempty"`

	// ExtAuth specifies the external authentication configuration for the policy.
	// This controls what external server to send requests to for authentication.
	// +optional
	ExtAuth *ExtAuthPolicy `json:"extAuth,omitempty"`

	// RateLimit specifies the rate limiting configuration for the policy.
	// This controls the rate at which requests are allowed to be processed.
	// +optional
	RateLimit *RateLimit `json:"rateLimit,omitempty"`

	// Cors specifies the CORS configuration for the policy.
	// +optional
	Cors *CorsPolicy `json:"cors,omitempty"`

	// Csrf specifies the Cross-Site Request Forgery (CSRF) policy for this traffic policy.
	// +optional
	Csrf *CSRFPolicy `json:"csrf,omitempty"`

	// HeaderModifiers defines the policy to modify request and response headers.
	// +optional
	HeaderModifiers *shared.HeaderModifiers `json:"headerModifiers,omitempty"`

	// RequestMirror configures the behavior of request mirrors defined by
	// HTTPRoute or GRPCRoute RequestMirror filters. It does not create request mirrors.
	// It can target HTTPRoutes, GRPCRoutes, or Gateways (including individual Gateway listeners
	// via sectionName). When attached above the route level it applies to every mirror on the
	// routes it covers, and a more-specific policy wins the whole block: its settings are not
	// combined field-by-field with a less-specific policy. If a covered route has no request
	// mirror, this has no effect.
	// +optional
	RequestMirror *RequestMirrorPolicy `json:"requestMirror,omitempty"`

	// AutoHostRewrite rewrites the Host header to the DNS name of the selected upstream.
	// NOTE: This field is only honored for HTTPRoute targets.
	// NOTE: If `autoHostRewrite` is set on a route that also has a [URLRewrite filter](https://gateway-api.sigs.k8s.io/reference/api-spec/main/spec/#httpurlrewritefilter)
	// configured to override the `hostname`, the `hostname` value will be used and `autoHostRewrite` will be ignored.
	// +optional
	AutoHostRewrite *bool `json:"autoHostRewrite,omitempty"`

	// Buffer can be used to set the maximum request size that will be buffered.
	// Requests exceeding this size will return a 413 response.
	// +optional
	Buffer *Buffer `json:"buffer,omitempty"`

	// GRPCWeb enables gRPC-Web on the targeted routes: browser gRPC-Web requests are converted
	// to gRPC before they reach the backend, and gRPC responses are converted back to gRPC-Web.
	// Requests that are not gRPC-Web (by `content-type`) pass through unchanged.
	// The backend must speak gRPC. A backend that already speaks gRPC-Web does not need this.
	// gRPC-Web is disabled unless a policy enables it. Set `grpcWeb: {}` to enable it, or
	// `grpcWeb: {disable: {}}` to disable it for routes covered by a broader policy that
	// enables it.
	// Browsers making cross-origin gRPC-Web calls also need a CORS policy that allows the
	// `x-grpc-web` and `x-user-agent` request headers and exposes the `grpc-status` and
	// `grpc-message` response headers.
	// +optional
	GRPCWeb *GRPCWebPolicy `json:"grpcWeb,omitempty"`

	// HTTPUpgrade configures HTTP protocol upgrades on the targeted routes.
	// Route-level upgrade settings override the matching upgrade type configured
	// on the listener. CONNECT termination is applied per route and cannot be
	// configured on a listener. After an upgrade is established, tunneled payload
	// is not inspected by HTTP filters. Authenticate and authorize the initial
	// upgrade request, enable upgrades only for trusted clients, and avoid request
	// buffering.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=type
	HTTPUpgrade []ProtocolUpgradeConfig `json:"httpUpgrade,omitempty"`

	// Timeouts defines the timeouts for requests.
	// It is applicable to HTTPRoutes, GRPCRoutes, and Gateways (including individual
	// Gateway listeners via sectionName), and ignored for other targeted kinds.
	// When attached above the route level, the timeouts apply to all routes it
	// covers; a route-level timeout (from a more specific TrafficPolicy or the
	// built-in HTTPRoute timeouts) takes precedence.
	// +optional
	Timeouts *shared.Timeouts `json:"timeouts,omitempty"`

	// Retry defines the policy for retrying requests.
	// It is applicable to HTTPRoutes, GRPCRoutes, Gateways, Gateway listeners, and
	// ListenerSets, and ignored for other targeted kinds.
	// When attached above the route level, the retry policy applies to all routes it
	// covers; a route-level retry policy (from a more specific TrafficPolicy or the
	// built-in HTTPRoute retry) takes precedence.
	// +optional
	Retry *Retry `json:"retry,omitempty"`

	// InternalRedirect handles upstream 3xx redirects inside the gateway.
	// Applies only to routes that forward traffic to a backend.
	// +optional
	InternalRedirect *InternalRedirect `json:"internalRedirect,omitempty"`

	// RBAC specifies the role-based access control configuration for the policy.
	// This defines the rules for authorization based on roles and permissions.
	// RBAC policies applied at different attachment points in the configuration
	// hierarchy are not cumulative, and only the most specific policy is enforced. This means an RBAC policy
	// attached to a route will override any RBAC policies applied to the gateway or listener.
	// +optional
	RBAC *shared.Authorization `json:"rbac,omitempty"`

	// JWT specifies the JWT authentication configuration for the policy.
	// This defines the JWT providers and their configurations.
	// +optional
	JWTAuth *JWTAuth `json:"jwtAuth,omitempty"`

	// UrlRewrite specifies URL rewrite rules for matching requests.
	// NOTE: This field is only honored for HTTPRoute targets.
	// +optional
	UrlRewrite *URLRewrite `json:"urlRewrite,omitempty"`

	// Compression configures response compression (per-route) and request/response
	// decompression (listener-level insertion triggered by route enable).
	// The response compression configuration is only honored for HTTPRoute targets.
	// +optional
	Compression *Compression `json:"compression,omitempty"`

	// BasicAuth specifies the HTTP basic authentication configuration for the policy.
	// This controls authentication using username/password credentials in the Authorization header.
	// +optional
	BasicAuth *BasicAuthPolicy `json:"basicAuth,omitempty"`

	// APIKeyAuth authenticates users based on a configured API Key.
	// +optional
	APIKeyAuth *APIKeyAuth `json:"apiKeyAuth,omitempty"`

	// OAuth2 specifies the configuration to use for OAuth2/OIDC.
	// Note: the OAuth2 filter does not protect against Cross-Site-Request-Forgery attacks on domains with cached
	// authentication (in the form of cookies). It is recommended to pair this with the CSRF policy to prevent
	// malicious social engineering.
	// +optional
	OAuth2 *OAuth2Policy `json:"oauth2,omitempty"`

	// Tracing configures per-route tracing overrides.
	// These settings override the listener-level tracing configuration
	// (configured via ListenerPolicy) for matched routes.
	// The tracing provider (e.g., OpenTelemetry collector endpoint) must be
	// configured at the listener level via ListenerPolicy. Without a listener-level
	// tracing provider, route-level settings have no effect.
	// NOTE: This field is only honored for HTTPRoute and GRPCRoute targets.
	// +optional
	Tracing *RouteTracing `json:"tracing,omitempty"`

	// FaultInjection configures fault injection for chaos engineering and
	// resiliency testing. Supports delay injection, abort injection,
	// and response rate limiting.
	// +optional
	FaultInjection *FaultInjectionPolicy `json:"faultInjection,omitempty"`

	// ACL configures IP-based access control for HTTP requests.
	// Rules are evaluated using longest-prefix matching on the effective client IP
	// from envoy base on settings. See the UseRemoteAddress, XffTrustedCIDRs,
	// XffNumTrustedHops settings under ListenerPolicy -> HttpSettings for details.
	//
	// When multiple TrafficPolicy objects target the same route, their ACL fields are
	// deep-merged by default: rules are unioned (higher-priority policy's rules first),
	// and singleton fields (defaultAction, denyResponse) are taken from the higher-priority
	// policy. If singleton fields conflict between policies, the merge falls back to
	// shallow (higher-priority policy wins entirely). Gateway-level and route-level ACL
	// policies are kept in separate merge groups and are never combined with each other;
	// a route-level ACL completely replaces the gateway-level ACL for that route.
	// +optional
	ACL *shared.ACLPolicy `json:"acl,omitempty"`

	// StatPrefix sets a custom prefix on the Envoy route so that per-route
	// statistics are emitted for the targeted routes. When set, Envoy emits stats under
	// `vhost.<vhost>.route.<statPrefix>.*`.
	//
	// The value is composed of stat-safe literal characters (letters, digits,
	// and `_ % . -`) and/or `{{ ... }}` template tokens that are substituted at
	// translation time with metadata from the route the policy is applied to.
	// The supported template variables are:
	//   - `{{route_name}}`: the name of the route resource (e.g. HTTPRoute).
	//   - `{{route_namespace}}`: the namespace of the route resource.
	//   - `{{rule_name}}`: the name of the matched route rule, or empty if the
	//     rule is unnamed.
	//
	// For example, `{{route_namespace}}.{{route_name}}` renders to
	// `my-ns.my-route`. Whitespace is permitted only inside the braces of a
	// template token; unmatched braces, unsupported variable names, and any
	// other characters are rejected.
	//
	// Recommended value: `{{route_namespace}}.{{route_name}}.{{rule_name}}`,
	// which uniquely identifies each route rule.
	//
	// NOTE: This field is only honored for HTTPRoute and GRPCRoute targets.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^([a-zA-Z0-9_%.-]|\{\{\s*(route_name|route_namespace|rule_name)\s*\}\})+$`
	StatPrefix *string `json:"statPrefix,omitempty"`
}

// RequestMirrorPolicy configures implementation-specific behavior for request mirrors.
// +kubebuilder:validation:MinProperties=1
type RequestMirrorPolicy struct {
	// DisableShadowHostSuffixAppend controls whether Envoy appends the "-shadow" suffix to the
	// Host/:authority header of mirrored requests. When true, the original Host/:authority is
	// preserved; when false, Envoy appends the suffix. Cross-policy precedence applies to the whole
	// RequestMirror block (see above), not to this field alone. If hostRewriteLiteral is set, Envoy
	// suppresses the suffix regardless of this field.
	// +optional
	DisableShadowHostSuffixAppend *bool `json:"disableShadowHostSuffixAppend,omitempty"`

	// HostRewriteLiteral replaces the entire Host/:authority header of mirrored requests with this
	// value. The original port is not preserved, so include a port here if the mirror destination
	// needs one. This implicitly disables appending the "-shadow" suffix, regardless of
	// disableShadowHostSuffixAppend.
	// +optional
	// +kubebuilder:validation:MinLength=1
	HostRewriteLiteral *string `json:"hostRewriteLiteral,omitempty"`
}

// ProtocolUpgradeConfig specifies configuration for an HTTP protocol upgrade.
// +kubebuilder:validation:XValidation:rule="!has(self.connect) || self.type.lowerAscii() == 'connect'",message="connect configuration is only allowed when type is CONNECT"
type ProtocolUpgradeConfig struct {
	// Type is the case-insensitive protocol upgrade token, such as "websocket",
	// "CONNECT", or "spdy/3.1". Do not configure the same token more than once,
	// including variants that differ only by letter case.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Type string `json:"type"`

	// Connect configures CONNECT-specific behavior. It is valid only when type
	// is "CONNECT".
	// +optional
	Connect *ConnectConfig `json:"connect,omitempty"`
}

// ConnectConfig specifies how CONNECT requests are forwarded upstream.
type ConnectConfig struct {
	// Terminate causes the gateway to terminate the CONNECT request and forward
	// the request payload upstream as raw TCP data. When false or omitted, the
	// CONNECT request is proxied upstream without termination.
	//
	// Because the payload is forwarded as raw bytes, configuring TLS for the
	// selected backend wraps those bytes in a separate upstream TLS session. Leave
	// backend TLS disabled when the payload must reach the upstream unchanged.
	// +optional
	Terminate *bool `json:"terminate,omitempty"`
}

// URLRewrite specifies URL rewrite rules using regular expressions.
// +kubebuilder:validation:AtLeastOneOf=pathRegex
type URLRewrite struct {
	// Path specifies the path rewrite configuration.
	// +optional
	PathRegex *PathRegexRewrite `json:"pathRegex,omitempty"`
}

// PathRegexRewrite specifies how to rewrite the URL path.
type PathRegexRewrite struct {
	// Pattern is the regex pattern that matches the URL path.
	// The pattern must be a valid RE2 regular expression.
	// If the HTTPRoute uses a RegularExpression path match, this field can use capture groups
	// from that match.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Pattern string `json:"pattern"`

	// Substitution is the replacement string for the matched pattern.
	// It can include backreferences to captured groups from the pattern (e.g., \1, \2)
	// or named groups (e.g., \g<name>).
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Substitution string `json:"substitution"`
}

// TransformationPolicy config is used to modify envoy behavior at a route level.
// These modifications can be performed on the request and response paths.
type TransformationPolicy struct {
	// Request is used to modify the request path.
	// +optional
	Request *Transform `json:"request,omitempty"`

	// Response is used to modify the response path.
	// +optional
	Response *Transform `json:"response,omitempty"`
}

// Transform defines the operations to be performed by the transformation.
// These operations may include changing the actual request/response but may also cause side effects.
// Side effects may include setting info that can be used in future steps (e.g. dynamic metadata) and can cause envoy to buffer.
type Transform struct {
	// Set is a list of headers and the value they should be set to.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Set []HeaderTransformation `json:"set,omitempty"`

	// Add is a list of headers to add to the request and what that value should be set to.
	// If there is already a header with these values then append the value as an extra entry.
	// Add is not supported on arm64 build, see docs/guides/transformation.md for details
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Add []HeaderTransformation `json:"add,omitempty"`

	// Remove is a list of header names to remove from the request/response.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	Remove []string `json:"remove,omitempty"`

	// Body controls both how to parse the body and if needed how to set.
	// If empty, body will not be buffered.
	// +optional
	Body *BodyTransformation `json:"body,omitempty"`

	// DynamicMetadata is a list of dynamic metadata entries to set.
	// The values are stored in Envoy dynamic metadata and can be used in access log
	// templates or consumed by other filters down the chain.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	DynamicMetadata []DynamicMetadataTransformation `json:"dynamicMetadata,omitempty"`
}

// DynamicMetadataTransformation defines a single dynamic metadata entry to set.
type DynamicMetadataTransformation struct {
	// Namespace is the dynamic metadata namespace.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Namespace string `json:"namespace"`

	// Key is the metadata key within the namespace.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Key string `json:"key"`

	// Value is the value to set in dynamic metadata.
	// +required
	Value DynamicMetadataValue `json:"value"`
}

// DynamicMetadataValue defines the value to set in dynamic metadata.
// Exactly one field must be set.
// +kubebuilder:validation:ExactlyOneOf=stringValue
type DynamicMetadataValue struct {
	// StringValue is an Inja template whose rendered output is stored as the metadata string value.
	// +optional
	// +kubebuilder:validation:MinLength=1
	StringValue *InjaTemplate `json:"stringValue,omitempty"`
}

type InjaTemplate string

// EnvoyHeaderName is the name of a header or pseudo header
// Based on gateway api v1.Headername but allows a singular : at the start
//
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=256
// +kubebuilder:validation:Pattern=`^:?[A-Za-z0-9!#$%&'*+\-.^_\x60|~]+$`
// +k8s:deepcopy-gen=false
type (
	HeaderName           string
	HeaderTransformation struct {
		// Name is the name of the header to interact with.
		// +required
		Name HeaderName `json:"name"`
		// Value is the Inja template to apply to generate the output value for the header.
		// +optional
		Value InjaTemplate `json:"value,omitempty"`
	}
)

// BodyparseBehavior defines how the body should be parsed
// If set to json and the body is not json then the filter will not perform the transformation.
// +kubebuilder:validation:Enum=AsString;AsJson;None
type BodyParseBehavior string

const (
	// BodyParseBehaviorAsString will parse the body as a string.
	BodyParseBehaviorAsString BodyParseBehavior = "AsString"
	// BodyParseBehaviorAsJSON will parse the body as a json object.
	BodyParseBehaviorAsJSON BodyParseBehavior = "AsJson"
	// BodyParseBehaviorNone will skip any body buffering and processing.
	BodyParseBehaviorNone BodyParseBehavior = "None"
)

// BodyTransformation controls how the body should be parsed and transformed.
type BodyTransformation struct {
	// ParseAs defines what auto formatting should be applied to the body.
	// This can make interacting with keys within a json body much easier if AsJson is selected.
	// When set to None, it will not buffer the body and will skip all body processing. In
	// addition, attempt to extract json variables from the body using inja template in the header
	// will result in 400 response.
	// +kubebuilder:default=AsString
	// +optional
	ParseAs BodyParseBehavior `json:"parseAs,omitempty"`

	// Value is the template to apply to generate the output value for the body.
	// Only Inja templates are supported. If ParseAs field is set to None,
	// this Value field is ignored and no body transformation will be done.
	// +optional
	Value *InjaTemplate `json:"value,omitempty"`
}

// RateLimit defines a rate limiting policy.
type RateLimit struct {
	// Local defines a local rate limiting policy.
	// +optional
	Local *LocalRateLimitPolicy `json:"local,omitempty"`

	// Global defines a global rate limiting policy using an external service.
	// +optional
	Global *RateLimitPolicy `json:"global,omitempty"`
}

// LocalRateLimitPolicy configures local rate limiting using a token bucket.
// +kubebuilder:validation:XValidation:rule="!has(self.shareAcrossGateway) || !self.shareAcrossGateway || has(self.tokenBucket)",message="shareAcrossGateway requires tokenBucket to be set"
type LocalRateLimitPolicy struct {
	// TokenBucket configures the local rate limiter's token bucket.
	//
	// Each Envoy pod keeps its own token buckets. The number of buckets depends on
	// the resource that the policy targets:
	//   - HTTPRoute: one bucket for each path match of the route. The maxTokens
	//     value applies to each path match separately, and not to the route as a
	//     whole. Path matches in the same rule also get separate buckets, so adding
	//     a path match to the route increases the total that the route admits. If
	//     the route matches more than one hostname, each hostname also gets its own
	//     bucket for each path match.
	//   - Gateway: one bucket for each generated Envoy route configuration, which
	//     covers one HTTP port or one HTTPS filter chain. All routes and hostnames
	//     on that port or filter chain share the bucket. Listeners on different
	//     ports, and separate HTTPS filter chains, get separate buckets, so the
	//     policy does not enforce a single limit across the whole Gateway.
	//   - HTTP listener (sectionName): one bucket for each hostname on the
	//     listener. Routes that share a hostname share a bucket.
	//   - HTTPS listener (sectionName): one bucket for the listener, which all of
	//     its hostnames share.
	//
	// To enforce one limit across many routes on the same port, target the
	// Gateway. If the Gateway has more than one port or HTTPS filter chain, each
	// one enforces the limit separately. To share the bucket across the replicas
	// of a Gateway, set shareAcrossGateway.
	//
	// Buckets are kept in memory by each Envoy pod and are not persisted. A
	// bucket starts full, with maxTokens tokens, and starts full again whenever
	// the pod restarts or Envoy reloads the configuration that holds the bucket.
	// That configuration is the Envoy route configuration of the HTTP port or
	// HTTPS filter chain, so any change to any route served there reloads it,
	// including a change that another route owner makes to their own HTTPRoute
	// on a shared Gateway. Changes to the listener reload it too.
	// shareAcrossGateway divides the rate between replicas but does not change
	// this. A local rate limit is therefore not a guarantee against other users
	// of the Gateway or across replicas. For limits that must hold, use global,
	// which counts requests in an external rate limit service.
	// +optional
	TokenBucket *TokenBucket `json:"tokenBucket,omitempty"`

	// PercentEnabled specifies the percentage of requests for which the rate limiter is enabled.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	PercentEnabled *int32 `json:"percentEnabled,omitempty"`

	// PercentEnforced specifies the percentage of requests for which the rate limiter is enforced.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	PercentEnforced *int32 `json:"percentEnforced,omitempty"`

	// ShareAcrossGateway applies the token bucket to the Gateway as a whole rather than to each
	// proxy replica individually. Each replica is given an even share of the bucket based on the
	// current number of replicas of the Gateway, so the configured rate is the total rate admitted
	// by all replicas combined. For example, with tokensPerFill=100 and fillInterval=1s, a Gateway
	// with 4 replicas admits 25 requests per second per gateway. Because the allocation is divided,
	// maxTokens must be greater than or equal to the number of replicas, otherwise no requests are
	// admitted.
	//
	// Defaults to false.
	// +optional
	ShareAcrossGateway *bool `json:"shareAcrossGateway,omitempty"`
}

// TokenBucket configures the burst capacity and refill rate of a token bucket.
type TokenBucket struct {
	// MaxTokens specifies the maximum number of tokens that the bucket can hold.
	// This value must be greater than or equal to 1.
	// It determines the burst capacity of the rate limiter.
	// +required
	// +kubebuilder:validation:Minimum=1
	MaxTokens int32 `json:"maxTokens"`

	// TokensPerFill specifies the number of tokens added to the bucket during each fill interval.
	// If not specified, it defaults to 1.
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	TokensPerFill *int32 `json:"tokensPerFill,omitempty"`

	// FillInterval defines the time duration between consecutive token fills.
	// This value must be a valid duration string (e.g., "1s", "500ms").
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('50ms')",message="must be at least 50ms"
	FillInterval metav1.Duration `json:"fillInterval"`
}

// RateLimitPolicy defines a global rate limiting policy using an external service.
type RateLimitPolicy struct {
	// Descriptors define the dimensions for rate limiting.
	// These values are passed to the rate limit service which applies configured limits based on them.
	// Each descriptor represents a single rate limit rule with one or more entries.
	// +required
	// +kubebuilder:validation:MinItems=1
	Descriptors []RateLimitDescriptor `json:"descriptors"`

	// ExtensionRef references a GatewayExtension that provides the global rate limit service.
	// +required
	ExtensionRef shared.NamespacedObjectReference `json:"extensionRef"`
}

// RateLimitDescriptor defines a descriptor for rate limiting.
// A descriptor is a group of entries that form a single rate limit rule.
type RateLimitDescriptor struct {
	// Entries are the individual components that make up this descriptor.
	// When translated to Envoy, these entries combine to form a single descriptor.
	// +required
	// +kubebuilder:validation:MinItems=1
	Entries []RateLimitDescriptorEntry `json:"entries"`
}

// RateLimitDescriptorEntryType defines the type of a rate limit descriptor entry.
// +kubebuilder:validation:Enum=Generic;Header;RemoteAddress;Path
type RateLimitDescriptorEntryType string

const (
	// RateLimitDescriptorEntryTypeGeneric represents a generic key-value descriptor entry.
	RateLimitDescriptorEntryTypeGeneric RateLimitDescriptorEntryType = "Generic"

	// RateLimitDescriptorEntryTypeHeader represents a descriptor entry that extracts its value from a request header.
	RateLimitDescriptorEntryTypeHeader RateLimitDescriptorEntryType = "Header"

	// RateLimitDescriptorEntryTypeRemoteAddress represents a descriptor entry that uses the client's IP address as its value.
	RateLimitDescriptorEntryTypeRemoteAddress RateLimitDescriptorEntryType = "RemoteAddress"

	// RateLimitDescriptorEntryTypePath represents a descriptor entry that uses the request path as its value.
	RateLimitDescriptorEntryTypePath RateLimitDescriptorEntryType = "Path"
)

// RateLimitDescriptorEntry defines a single entry in a rate limit descriptor.
// Only one entry type may be specified.
// +kubebuilder:validation:XValidation:message="exactly one entry type must be specified",rule="(has(self.type) && (self.type == 'Generic' && has(self.generic) && !has(self.header)) || (self.type == 'Header' && has(self.header) && !has(self.generic)) || (self.type == 'RemoteAddress' && !has(self.generic) && !has(self.header)) || (self.type == 'Path' && !has(self.generic) && !has(self.header)))"
type RateLimitDescriptorEntry struct {
	// Type specifies what kind of rate limit descriptor entry this is.
	// +required
	Type RateLimitDescriptorEntryType `json:"type"`

	// Generic contains the configuration for a generic key-value descriptor entry.
	// This field must be specified when Type is Generic.
	// +optional
	Generic *RateLimitDescriptorEntryGeneric `json:"generic,omitempty"`

	// Header specifies a request header to extract the descriptor value from.
	// This field must be specified when Type is Header.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Header *string `json:"header,omitempty"`
}

// RateLimitDescriptorEntryGeneric defines a generic key-value descriptor entry.
type RateLimitDescriptorEntryGeneric struct {
	// Key is the name of this descriptor entry.
	// +required
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// Value is the static value for this descriptor entry.
	// +required
	// +kubebuilder:validation:MinLength=1
	Value string `json:"value"`
}

type CorsPolicy struct {
	// +kubebuilder:pruning:PreserveUnknownFields
	*gwv1.HTTPCORSFilter `json:",inline"`

	// Disable the CORS filter.
	// Can be used to disable CORS policies applied at a higher level in the config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// CSRFPolicy can be used to set percent of requests for which the CSRF filter is enabled,
// enable shadow-only mode where policies will be evaluated and tracked, but not enforced and
// add additional source origins that will be allowed in addition to the destination origin.
//
// +kubebuilder:validation:AtMostOneOf=percentageEnabled;percentageShadowed
type CSRFPolicy struct {
	// Specifies the percentage of requests for which the CSRF filter is enabled.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	PercentageEnabled *int32 `json:"percentageEnabled,omitempty"`

	// Specifies that CSRF policies will be evaluated and tracked, but not enforced.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	PercentageShadowed *int32 `json:"percentageShadowed,omitempty"`

	// Specifies additional source origins that will be allowed in addition to the destination origin.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	AdditionalOrigins []shared.StringMatcher `json:"additionalOrigins,omitempty"`
}

// APIKeySource defines where to extract the API key from within a single key source.
// Within a single key source, if multiple types are specified, precedence is:
// header > query parameter > cookie. The header is checked first, and only falls back
// to query parameter if the header is not present, then to cookie if both header and query
// are not present.
// +kubebuilder:validation:AtLeastOneOf=header;query;cookie
type APIKeySource struct {
	// header specifies the name of the header that contains the API key.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Header *string `json:"header,omitempty"`

	// query specifies the name of the query parameter that contains the API key.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Query *string `json:"query,omitempty"`

	// cookie specifies the name of the cookie that contains the API key.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Cookie *string `json:"cookie,omitempty"`
}

// +kubebuilder:validation:ExactlyOneOf=secretRef;secretSelector;disable
type APIKeyAuth struct {
	// keySources specifies the list of key sources to extract the API key from.
	// Key sources are processed in array order and the first one that successfully
	// extracts a key is used. Within each key source, if multiple types (header, query, cookie) are
	// specified, precedence is: header > query parameter > cookie.
	//
	// If empty, defaults to a single key source with header "api-key".
	//
	// Example:
	//   keySources:
	//   - header: "X-API-KEY"
	//   - query: "api_key"
	//   - header: "Authorization"
	//     query: "token"
	//     cookie: "auth_token"
	//
	// In this example, the system will:
	// 1. First try header "X-API-KEY"
	// 2. If not found, try query parameter "api_key"
	// 3. If not found, try header "Authorization" (then query "token", then cookie "auth_token" within that key source)
	//
	// +kubebuilder:validation:MinItems=0
	// +kubebuilder:validation:MaxItems=16
	// +optional
	KeySources []APIKeySource `json:"keySources,omitempty"`

	// forwardCredential controls whether the API key is included in the request sent to the upstream.
	// If false (default), the API key is removed from the request before sending to upstream.
	// If true, the API key is included in the request sent to upstream.
	// This applies to all configured key sources (header, query parameter, or cookie).
	// +optional
	ForwardCredential *bool `json:"forwardCredential,omitempty"`

	// clientIdHeader specifies the header name to forward the authenticated client identifier.
	// If not specified, the client identifier will not be forwarded in any header.
	// Example: "x-client-id"
	// +optional
	ClientIdHeader *string `json:"clientIdHeader,omitempty"`

	// secretRef references a Kubernetes secret storing a set of API Keys. If there are many keys, 'secretSelector' can be
	// used instead.
	//
	// Each entry in the Secret represents one API Key. The key is an arbitrary identifier.
	// The value is a string, representing the API Key.
	//
	// Example:
	//
	// apiVersion: v1
	// kind: Secret
	// metadata:
	//   name: api-key
	// stringData:
	//   client1: "k-123"
	//   client2: "k-456"
	//
	// +optional
	SecretRef *gwv1.SecretObjectReference `json:"secretRef,omitempty"`

	// secretSelector selects multiple secrets containing API Keys.
	//
	// Each API key value must identify one client. Envoy rejects a configuration that contains the same
	// key value twice, so kgateway handles duplicates before it sends the configuration:
	//   - If the same entry name and key value appear in more than one selected secret, for example
	//     because you copied a secret to another namespace, kgateway uses the credential once.
	//   - If two different entry names share a key value, kgateway cannot tell which client the key
	//     identifies. The policy reports Accepted=False with the reason Invalid, and the status
	//     message names both entries and their secrets but not the key value. The routes that the
	//     policy applies to return a 500 response.
	//
	// Each entry in the Secret represents one API Key. The key is an arbitrary identifier.
	// The value is a string, representing the API Key.
	//
	// Example:
	//
	// apiVersion: v1
	// kind: Secret
	// metadata:
	//   name: api-key
	// stringData:
	//   client1: "k-123"
	//   client2: "k-456"
	//
	// +optional
	SecretSelector *LabelSelector `json:"secretSelector,omitempty"`

	// Disable the API key authentication filter.
	// Can be used to disable API key authentication policies applied at a higher level in the config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// LabelSelector selects resources using label selectors.
type LabelSelector struct {
	// Label selector to select the target resource.
	// +required
	MatchLabels map[string]string `json:"matchLabels"`
}

// +kubebuilder:validation:ExactlyOneOf=maxRequestSize;disable
// +kubebuilder:validation:XValidation:message="filterStage cannot be set when disable is set",rule="!(has(self.disable) && has(self.filterStage))"
// +kubebuilder:validation:XValidation:message="filterStage.weight has no effect for buffer and must be 0: a filter chain carries at most one buffer filter, so there is nothing to break ties against",rule="!has(self.filterStage) || self.filterStage.weight == 0"
// +kubebuilder:validation:XValidation:message="storage cannot be set when disable is set",rule="!(has(self.disable) && has(self.storage))"
// +kubebuilder:validation:XValidation:message="storage.disk.memoryBufferSize (default 1Mi) must be less than maxRequestSize",rule="!has(self.maxRequestSize) || !has(self.storage) || !has(self.storage.disk) || quantity(has(self.storage.disk.memoryBufferSize) ? string(self.storage.disk.memoryBufferSize) : '1Mi').isLessThan(quantity(string(self.maxRequestSize)))"
type Buffer struct {
	// MaxRequestSize sets the maximum size in bytes of a message body to buffer.
	// Requests exceeding this size will receive HTTP 413.
	// Example format: "1Mi", "512Ki", "1Gi"
	// +optional
	// +kubebuilder:validation:XValidation:message="maxRequestSize must be greater than 0 and less than 4Gi",rule="(type(self) == int && int(self) > 0 && int(self) < 4294967296) || (type(self) == string && quantity(self).isGreaterThan(quantity('0')) && quantity(self).isLessThan(quantity('4Gi')))"
	MaxRequestSize *resource.Quantity `json:"maxRequestSize,omitempty"`

	// Disable the buffer filter.
	// Can be used to disable buffer policies applied at a higher level in the config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`

	// FilterStage sets the buffer filter's position in the HTTP filter chain.
	// By default, it runs after authentication, authorization, and rate limiting.
	// Place it before filters that read or hold the body, such as ext_proc or body
	// transformations, to enforce maxRequestSize before those filters consume it.
	// Earlier buffering uses memory even for requests that later filters reject.
	//
	// Placement affects every route on the listener. If policies request different
	// stages, the earliest wins. Policies that only set disable do not affect
	// placement. Per-route maxRequestSize and disable overrides still apply.
	// Keep stages consistent or use separate listeners to avoid moving buffering
	// earlier for other routes.
	//
	// Request decompressors stay ahead of the buffer so maxRequestSize applies to
	// the decompressed body. Placing the buffer at Fault also moves decompression
	// ahead of fault injection, CORS, and ext_proc filters staged at Fault for all
	// routes on the listener.
	//
	// filterStage.weight must be 0.
	// +optional
	FilterStage *FilterStageSpec `json:"filterStage,omitempty"`

	// Storage selects where buffered request bytes are held. This field is
	// experimental.
	//
	// When unset, the request body is held entirely in proxy memory, up to
	// maxRequestSize. Setting disk keeps at most memoryBufferSize bytes of each
	// request in memory and spills the rest to a directory on the proxy, which
	// avoids proxy memory growth for large request bodies at the cost of disk
	// I/O and local ephemeral storage. maxRequestSize still limits the total
	// size of the request body, memory and disk combined, and larger requests
	// still receive HTTP 413. Response bodies are not buffered.
	//
	// Disk storage needs a writable directory in the proxy container. The
	// default proxy container has a read-only root filesystem, so mount a
	// volume (for example an emptyDir) through the GatewayParameters
	// extraVolumes and envoyContainer extraVolumeMounts fields and set
	// disk.path to its mount path. Without one, buffered requests fail with
	// HTTP 500 instead of being limited.
	//
	// A listener cannot mix disk storage with memory storage: if any buffer
	// policy on a listener sets storage.disk, every buffer policy on that
	// listener must set it too, and buffer.disable cannot be used to turn disk
	// buffering off for a route. Use separate listeners instead.
	// +optional
	Storage *BufferStorage `json:"storage,omitempty"`
}

// BufferStorage selects where the buffer filter holds request bytes.
// +kubebuilder:validation:ExactlyOneOf=disk
type BufferStorage struct {
	// Disk buffers request bytes past an in-memory threshold to a directory on
	// the proxy.
	// +optional
	Disk *BufferDiskStorage `json:"disk,omitempty"`
}

// BufferDiskStorage configures disk-backed request buffering.
type BufferDiskStorage struct {
	// Path is the directory buffered request bytes are written to. It must be
	// writable by the proxy, for example a volume mounted through the
	// GatewayParameters extraVolumeMounts field. Defaults to the TMPDIR
	// environment variable of the proxy, or /tmp if TMPDIR is unset; neither is
	// writable under the default proxy security context.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Path *string `json:"path,omitempty"`

	// MemoryBufferSize is the number of bytes of each request held in memory
	// before the rest is written to disk. Must be less than maxRequestSize.
	// Defaults to 1Mi.
	// Example format: "1Mi", "512Ki"
	// +optional
	// +kubebuilder:validation:XValidation:message="memoryBufferSize must be greater than 0 and less than 4Gi",rule="(type(self) == int && int(self) > 0 && int(self) < 4294967296) || (type(self) == string && quantity(self).isGreaterThan(quantity('0')) && quantity(self).isLessThan(quantity('4Gi')))"
	MemoryBufferSize *resource.Quantity `json:"memoryBufferSize,omitempty"`
}

// Compression configures HTTP response compression and request decompression behavior.
// +kubebuilder:validation:AtLeastOneOf=responseCompression;requestDecompression
type Compression struct {
	// ResponseCompression controls response compression to the downstream.
	// If set, responses with a matching `Accept-Encoding` header and certain textual content types will be compressed.
	// The compression codecs default to gzip and can be selected via `responseCompression.libraries`,
	// which Envoy negotiates against the request's `Accept-Encoding` header.
	// The content-types that will be compressed are:
	// - `application/javascript`
	// - `application/json`
	// - `application/xhtml+xml`
	// - `image/svg+xml`
	// - `text/css`
	// - `text/html`
	// - `text/plain`
	// - `text/xml`
	// +optional
	ResponseCompression *ResponseCompression `json:"responseCompression,omitempty"`

	// RequestDecompression controls request decompression.
	// If set, request bodies in the configured codecs are decompressed before forwarding.
	// +optional
	RequestDecompression *RequestDecompression `json:"requestDecompression,omitempty"`
}

// CompressionLibrary identifies a compression codec used to compress responses or decompress requests.
// +kubebuilder:validation:Enum=Gzip;Brotli;Zstd
type CompressionLibrary string

const (
	// CompressionGzip selects the gzip compressor.
	CompressionGzip CompressionLibrary = "Gzip"
	// CompressionBrotli selects the brotli compressor.
	CompressionBrotli CompressionLibrary = "Brotli"
	// CompressionZstd selects the zstd compressor.
	CompressionZstd CompressionLibrary = "Zstd"
)

// ResponseCompression configures response compression.
type ResponseCompression struct {
	// Libraries lists the compression codecs to offer for responses.
	// Envoy negotiates the codec based on the downstream request's `Accept-Encoding` header,
	// picking the highest-quality codec the client accepts. On equal quality the client's
	// ordering decides. If the client accepts none of the offered codecs, the response is
	// sent uncompressed.
	// Defaults to [Gzip].
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y == x))",message="libraries must not contain duplicates"
	// +kubebuilder:default={Gzip}
	Libraries []CompressionLibrary `json:"libraries,omitempty"`

	// Disables compression.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// RequestDecompression enables request decompression.
type RequestDecompression struct {
	// Libraries lists the codecs to decompress on request bodies. Envoy selects the decompressor
	// by the request's `Content-Encoding` header, so the list order is not significant. Request
	// bodies encoded with a codec not in this list are passed through to the backend unchanged.
	// Defaults to [Gzip].
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y == x))",message="libraries must not contain duplicates"
	// +kubebuilder:default={Gzip}
	Libraries []CompressionLibrary `json:"libraries,omitempty"`

	// Disables decompression.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// GRPCWebPolicy configures gRPC-Web to gRPC conversion.
type GRPCWebPolicy struct {
	// Disable gRPC-Web.
	// Can be used to disable gRPC-Web enabled by a policy applied at a higher level in the
	// config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// RouteTracing configures per-route tracing overrides.
// These settings override the listener-level tracing configuration for matched routes.
// The tracing provider (e.g., OpenTelemetry collector endpoint) must still be
// configured at the listener level via ListenerPolicy. Without a listener-level tracing
// provider, route-level settings have no effect.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/route/v3/route_components.proto#config-route-v3-tracing
//
// +kubebuilder:validation:XValidation:rule="!has(self.disable) || (!has(self.clientSampling) && !has(self.randomSampling) && !has(self.overallSampling) && !has(self.attributes))",message="disable is mutually exclusive with other tracing fields"
type RouteTracing struct {
	// Target percentage of requests that will be force traced if the
	// x-client-trace-id header is set. Overrides the listener-level setting.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	ClientSampling *int32 `json:"clientSampling,omitempty"`

	// Target percentage of requests that will be randomly selected for
	// trace generation. Overrides the listener-level setting.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	RandomSampling *int32 `json:"randomSampling,omitempty"`

	// Target percentage of requests that will be traced after all other
	// sampling checks have been applied. This acts as an upper limit on
	// the total configured sampling rate. Overrides the listener-level setting.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	OverallSampling *int32 `json:"overallSampling,omitempty"`

	// Additional attributes to add to active spans for this route.
	// These are merged with listener-level attributes configured via ListenerPolicy.
	// On name collision, route-level attributes take priority.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	Attributes []CustomAttribute `json:"attributes,omitempty"`

	// Disable tracing for this route.
	// Can be used to disable tracing for specific routes when listener-level
	// tracing is configured via ListenerPolicy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// FaultInjectionPolicy configures fault injection for testing service resiliency.
// At least one of delay, abort, responseRateLimit, or disable must be specified.
//
// +kubebuilder:validation:AtLeastOneOf=delay;abort;responseRateLimit;disable
type FaultInjectionPolicy struct {
	// Delay injects latency into requests before forwarding upstream.
	// +optional
	Delay *FaultDelay `json:"delay,omitempty"`

	// Abort injects HTTP or gRPC errors to terminate requests early.
	// +optional
	Abort *FaultAbort `json:"abort,omitempty"`

	// ResponseRateLimit limits the response body data rate to simulate
	// slow or degraded upstream connections.
	// +optional
	ResponseRateLimit *FaultResponseRateLimit `json:"responseRateLimit,omitempty"`

	// MaxActiveFaults limits the number of concurrent active faults.
	// When this limit is reached, new requests will not have faults injected.
	// If not specified, defaults to unlimited.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=4294967295
	// +kubebuilder:validation:Format=uint32
	MaxActiveFaults *uint32 `json:"maxActiveFaults,omitempty"`

	// Disable the fault injection filter.
	// Can be used to disable fault injection policies applied at a higher level
	// in the config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// FaultDelay configures latency injection.
type FaultDelay struct {
	// FixedDelay is the duration to delay before forwarding the request.
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="must be at least 1ms"
	// +kubebuilder:validation:XValidation:rule="duration(self) <= duration('1h')",message="must not exceed 1h"
	FixedDelay metav1.Duration `json:"fixedDelay"`

	// Percentage of requests to inject the delay on. Defaults to 100.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=100
	Percentage *int32 `json:"percentage,omitempty"`
}

// FaultAbort configures request abort injection.
//
// +kubebuilder:validation:ExactlyOneOf=httpStatus;grpcStatus
type FaultAbort struct {
	// HttpStatus is the HTTP status code to return when aborting a request.
	// +optional
	// +kubebuilder:validation:Minimum=200
	// +kubebuilder:validation:Maximum=599
	HttpStatus *int32 `json:"httpStatus,omitempty"`

	// GrpcStatus is the gRPC status code to return when aborting a request.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=16
	GrpcStatus *int32 `json:"grpcStatus,omitempty"`

	// Percentage of requests to abort. Defaults to 100.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=100
	Percentage *int32 `json:"percentage,omitempty"`
}

// FaultResponseRateLimit configures response body rate limiting to simulate
// slow upstream connections.
type FaultResponseRateLimit struct {
	// KbitsPerSecond limits the response rate to the specified kilobits per second.
	// +required
	// +kubebuilder:validation:Minimum=1
	KbitsPerSecond uint64 `json:"kbitsPerSecond"`

	// Percentage of requests to apply the rate limit on. Defaults to 100.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=100
	Percentage *int32 `json:"percentage,omitempty"`
}
