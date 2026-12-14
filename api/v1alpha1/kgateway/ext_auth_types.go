package kgateway

import (
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
)

// ExtAuthPolicy configures external authentication/authorization for a route.
// This policy will determine the ext auth server to use and how to talk to it.
// Note that most of these fields are passed along as is to Envoy.
// For more details on particular fields please see the Envoy ExtAuth documentation.
// https://raw.githubusercontent.com/envoyproxy/envoy/f910f4abea24904aff04ec33a00147184ea7cffa/api/envoy/extensions/filters/http/ext_authz/v3/ext_authz.proto
//
// +kubebuilder:validation:ExactlyOneOf=extensionRef;disable
type ExtAuthPolicy struct {
	// ExtensionRef references the GatewayExtension that should be used for auth.
	// +optional
	ExtensionRef *shared.NamespacedObjectReference `json:"extensionRef,omitempty"`

	// WithRequestBody overrides how the request body is buffered and sent to the
	// auth service referenced by extensionRef, on the routes this policy applies to.
	// Set maxRequestBytes to buffer the body, or disable to turn off buffering that
	// the GatewayExtension enables.
	// Warning buffering has implications for streaming and therefore performance.
	// +optional
	WithRequestBody *ExtAuthRouteBufferSettings `json:"withRequestBody,omitempty"`

	// Additional context for the auth service.
	// +optional
	ContextExtensions map[string]string `json:"contextExtensions,omitempty"`

	// Disable all external auth filters.
	// Can be used to disable external auth policies applied at a higher level in the config hierarchy.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// ExtAuthBufferSettings configures how the request body should be buffered.
type ExtAuthBufferSettings struct {
	// MaxRequestBytes sets the maximum size of a message body to buffer.
	// Requests exceeding this size will receive HTTP 413 and not be sent to the auth service.
	// +required
	// +kubebuilder:validation:Minimum=1
	MaxRequestBytes int32 `json:"maxRequestBytes"`

	// AllowPartialMessage determines if partial messages should be allowed.
	// When true, requests will be sent to the auth service even if they exceed maxRequestBytes.
	// The default behavior is false.
	// +optional
	// +kubebuilder:default=false
	AllowPartialMessage bool `json:"allowPartialMessage,omitempty"`

	// PackAsBytes determines if the body should be sent as raw bytes.
	// When true, the body is sent as raw bytes in the raw_body field.
	// When false, the body is sent as UTF-8 string in the body field.
	// The default behavior is false.
	// +optional
	// +kubebuilder:default=false
	PackAsBytes bool `json:"packAsBytes,omitempty"`
}

// ExtAuthRouteBufferSettings configures request body buffering for one ext auth
// provider on the routes a TrafficPolicy applies to. Exactly one of maxRequestBytes
// or disable must be set.
//
// It has no packAsBytes: Envoy reads that setting only from the GatewayExtension.
//
// +kubebuilder:validation:ExactlyOneOf=maxRequestBytes;disable
// +kubebuilder:validation:XValidation:rule="!(has(self.disable) && has(self.allowPartialMessage) && self.allowPartialMessage)",message="allowPartialMessage cannot be set when disable is set"
type ExtAuthRouteBufferSettings struct {
	// MaxRequestBytes sets the maximum size of a message body to buffer.
	// Requests exceeding this size will receive HTTP 413 and not be sent to the auth service.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxRequestBytes *int32 `json:"maxRequestBytes,omitempty"`

	// AllowPartialMessage determines if partial messages should be allowed.
	// When true, requests will be sent to the auth service even if they exceed maxRequestBytes.
	// The default behavior is false.
	// +optional
	AllowPartialMessage bool `json:"allowPartialMessage,omitempty"`

	// Disable turns off request body buffering that the GatewayExtension enables.
	// The auth check then runs on headers alone: the request body is not sent to
	// the auth service, and the GatewayExtension's maxRequestBytes limit does not
	// apply. Use it for routes that carry large or streaming bodies.
	//
	// Unlike extAuth.disable, this follows normal policy priority: a policy that
	// wins the merge for this provider replaces it, together with its
	// contextExtensions.
	// +optional
	Disable *shared.PolicyDisable `json:"disable,omitempty"`
}

// ExtAuthProvider defines the configuration for an ExtAuth provider.
// +kubebuilder:validation:ExactlyOneOf=grpcService;httpService
// +kubebuilder:validation:XValidation:rule="!has(self.metadataContextNamespaces) || has(self.grpcService)",message="metadataContextNamespaces can only be set when grpcService is set"
type ExtAuthProvider struct {
	// GrpcService is the GRPC service that will handle the auth.
	// Mutually exclusive with HttpService.
	// +optional
	GrpcService *ExtGrpcService `json:"grpcService,omitempty"`

	// HttpService is the HTTP service that will handle the auth.
	// Mutually exclusive with GrpcService.
	// +optional
	HttpService *ExtHttpService `json:"httpService,omitempty"`

	// HeadersToForward specifies which headers from the client request should be
	// forwarded to the external authorization service.
	//
	// HTTP services by default have the following headers forwarded: Host, Method, Path, Content-Length, Authorization.
	//
	// If this field is omitted, gRPC services will have all client request headers forwarded,
	// while HTTP services will only receive the default headers described above.
	//
	// Common examples: ["cookie", "authorization", "x-forwarded-for"]
	// More info is available on the [Envoy docs](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/http/ext_authz/v3/ext_authz.proto#envoy-v3-api-field-extensions-filters-http-ext-authz-v3-extauthz-allowed-headers)
	// +optional
	HeadersToForward []string `json:"headersToForward,omitempty"`

	// MetadataContextNamespaces specifies dynamic metadata namespaces to include in
	// gRPC authorization requests. Implementations may additionally include namespaces
	// required by enabled features. Omitting this field or specifying an empty list
	// does not suppress implementation-required namespaces.
	//
	// Only metadata that earlier filters have already written when the ext auth
	// filter runs is included.
	//
	// Envoy only sends the metadata context to gRPC services, so this field can only
	// be set together with grpcService.
	// More info is available on the [Envoy docs](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/http/ext_authz/v3/ext_authz.proto#envoy-v3-api-field-extensions-filters-http-ext-authz-v3-extauthz-metadata-context-namespaces)
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	MetadataContextNamespaces []string `json:"metadataContextNamespaces,omitempty"`

	// FailOpen determines if requests are allowed when the ext auth service is unavailable.
	// Defaults to false, meaning requests will be denied if the ext auth service is unavailable.
	// +optional
	// +kubebuilder:default=false
	FailOpen bool `json:"failOpen,omitempty"`

	// ClearRouteCache determines if the route cache should be cleared to allow the
	// external authentication service to correctly affect routing decisions.
	// +optional
	// +kubebuilder:default=false
	ClearRouteCache bool `json:"clearRouteCache,omitempty"`

	// WithRequestBody allows the request body to be buffered and sent to the auth service.
	// Warning: buffering has implications for streaming and therefore performance.
	// +optional
	WithRequestBody *ExtAuthBufferSettings `json:"withRequestBody,omitempty"`

	// StatusOnError sets the HTTP status response code that is returned to the client when the
	// auth server returns an error or cannot be reached. Must be one of the status codes
	// that Envoy defines (envoy.type.v3.StatusCode): 100, 200-208, 226, 300-305, 307, 308,
	// 400-417, 421-424, 426, 428, 429, 431, 500-508, 510 or 511.
	// The default matches the deny response code of 403 Forbidden.
	// +optional
	// +kubebuilder:default=403
	// +kubebuilder:validation:Enum=100;200;201;202;203;204;205;206;207;208;226;300;301;302;303;304;305;307;308;400;401;402;403;404;405;406;407;408;409;410;411;412;413;414;415;416;417;421;422;423;424;426;428;429;431;500;501;502;503;504;505;506;507;508;510;511
	StatusOnError int32 `json:"statusOnError,omitempty"`

	// StatPrefix is an optional prefix to include when emitting stats from the extauthz filter,
	// enabling different instances of the filter to have unique stats.
	// +optional
	// +kubebuilder:validation:MinLength=1
	StatPrefix *string `json:"statPrefix,omitempty"`
}
