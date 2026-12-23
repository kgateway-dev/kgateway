package kgateway

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
)

// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=backendconfigpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=backendconfigpolicies/status,verbs=get;update;patch

// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Accepted')].status",description="Backend config policy acceptance status"
// +kubebuilder:printcolumn:name="Attached",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Attached')].status",description="Backend config policy attachment status"

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={app=kgateway,app.kubernetes.io/name=kgateway,gateway.networking.k8s.io/policy=Direct}
// +kubebuilder:resource:categories=kgateway
// +kubebuilder:subresource:status
type BackendConfigPolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec BackendConfigPolicySpec `json:"spec"`
	// +optional
	Status gwv1.PolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type BackendConfigPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BackendConfigPolicy `json:"items"`
}

// BackendConfigPolicySpec defines the desired state of BackendConfigPolicy.
//
// +kubebuilder:validation:AtMostOneOf=http1ProtocolOptions;http2ProtocolOptions
// +kubebuilder:validation:XValidation:rule="!has(self.tunnel) || !has(self.targetSelectors)",message="tunnel does not support targetSelectors"
// +kubebuilder:validation:XValidation:rule="!has(self.tunnel) || (has(self.targetRefs) && self.targetRefs.all(r, r.group == 'gateway.kgateway.dev' && r.kind == 'Backend'))",message="tunnel requires targetRefs that reference Backends"
type BackendConfigPolicySpec struct {
	// TargetRefs specifies the target references to attach the policy to.
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(r, (r.group == '' && r.kind == 'Service') || (r.group == 'gateway.kgateway.dev' && r.kind == 'Backend') || (r.group == 'networking.istio.io' && r.kind == 'Hostname'))",message="TargetRefs must reference either a Kubernetes Service, a Backend, or an Istio Hostname"
	TargetRefs []shared.LocalPolicyTargetReference `json:"targetRefs,omitempty"`

	// TargetSelectors specifies the target selectors to select resources to attach the policy to.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.all(r, (r.group == '' && r.kind == 'Service') || (r.group == 'gateway.kgateway.dev' && r.kind == 'Backend') || (r.group == 'networking.istio.io' && r.kind == 'Hostname'))",message="TargetSelectors must reference either a Kubernetes Service, a Backend, or an Istio Hostname"
	TargetSelectors []shared.LocalPolicyTargetSelector `json:"targetSelectors,omitempty"`

	// The timeout for new network connections to hosts in the cluster. Must be at least 1ms.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="must be at least 1ms"
	ConnectTimeout *metav1.Duration `json:"connectTimeout,omitempty"`

	// DNS contains DNS configuration. Note that this only applies to backends that resolve to Envoy DNS clusters, i.e.,
	// Backends of type Static, AWS, or GCP.
	// +optional
	DNS *DNS `json:"dns,omitempty"`

	// Soft limit on the size of the cluster's connections read and write buffers.
	// If unspecified, an implementation-defined default is applied (1MiB).
	// +optional
	// +kubebuilder:validation:Minimum=0
	PerConnectionBufferLimitBytes *int32 `json:"perConnectionBufferLimitBytes,omitempty"`

	// Configure OS-level TCP keepalive checks.
	// +optional
	TCPKeepalive *TCPKeepalive `json:"tcpKeepalive,omitempty"`

	// Additional options when handling HTTP requests upstream, applicable to
	// both HTTP1 and HTTP2 requests.
	// +optional
	CommonHttpProtocolOptions *CommonHttpProtocolOptions `json:"commonHttpProtocolOptions,omitempty"`

	// Additional options when handling HTTP1 requests upstream.
	// +optional
	Http1ProtocolOptions *Http1ProtocolOptions `json:"http1ProtocolOptions,omitempty"`

	// Http2ProtocolOptions contains the options necessary to configure HTTP/2 backends.
	// Note: Http2ProtocolOptions can only be applied to HTTP/2 backends.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-http2protocoloptions) for more details.
	// +optional
	Http2ProtocolOptions *Http2ProtocolOptions `json:"http2ProtocolOptions,omitempty"`

	// TLS contains the options necessary to configure a backend to use TLS origination.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/transport_sockets/tls/v3/tls.proto#envoy-v3-api-msg-extensions-transport-sockets-tls-v3-upstreamtlscontext) for more details.
	// +optional
	TLS *TLS `json:"tls,omitempty"`

	// LoadBalancer contains the options necessary to configure the load balancer.
	// +optional
	LoadBalancer *LoadBalancer `json:"loadBalancer,omitempty"`

	// HealthCheck contains the options necessary to configure the health check.
	// +optional
	HealthCheck *HealthCheck `json:"healthCheck,omitempty"`

	// OutlierDetection contains the options necessary to configure passive health checking.
	// +optional
	OutlierDetection *OutlierDetection `json:"outlierDetection,omitempty"`

	// CircuitBreakers contains the options necessary to configure circuit breaking.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/circuit_breaking) for more details.
	// +optional
	CircuitBreakers *CircuitBreakers `json:"circuitBreakers,omitempty"`

	// UpstreamProxyProtocol configures the PROXY protocol for upstream connections to the backend.
	// When enabled, the proxy protocol header is prepended to upstream connections,
	// allowing backend services to see the original client connection information.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/transport_sockets/proxy_protocol/v3/upstream_proxy_protocol.proto) for more details.
	// +optional
	UpstreamProxyProtocol *UpstreamProxyProtocol `json:"upstreamProxyProtocol,omitempty"`

	// Tunnel sends Backend connections through an HTTP CONNECT proxy.
	// Destination TLS uses tls; proxy TLS uses the proxy backend's policy.
	// Requires Backend targetRefs; targetSelectors are not supported.
	// +optional
	Tunnel *Tunnel `json:"tunnel,omitempty"`

	// SessionPersistence pins a client to one endpoint of the backend using a
	// cookie or header. It applies to HTTPRoutes and GRPCRoutes that reference
	// the backend, and has no effect on TCPRoutes or TLSRoutes. When a route
	// splits traffic, it only pins a client to an endpoint within the backend
	// chosen by the split. When set, it takes precedence over the
	// sessionPersistence field of an HTTPRoute or GRPCRoute rule.
	//
	// This field is experimental and subject to breaking changes. It mirrors the
	// experimental Gateway API SessionPersistence type (v1.7).
	// +optional
	SessionPersistence *SessionPersistence `json:"sessionPersistence,omitempty"`
}

// SessionPersistence defines the desired state of SessionPersistence.
// It mirrors the Gateway API v1.7 SessionPersistence type.
//
// This type is experimental and subject to breaking changes.
// +kubebuilder:validation:XValidation:message="AbsoluteTimeout must be specified when cookie lifetimeType is Permanent",rule="!has(self.cookie) || !has(self.cookie.lifetimeType) || self.cookie.lifetimeType != 'Permanent' || has(self.absoluteTimeout)"
// +kubebuilder:validation:XValidation:message="cookie must be nil if type is not Cookie",rule="!has(self.cookie) || self.type == 'Cookie'"
// +kubebuilder:validation:XValidation:message="cookie must be specified for Cookie type",rule="self.type != 'Cookie' || has(self.cookie)"
// +kubebuilder:validation:XValidation:message="header must be nil if type is not Header",rule="!has(self.header) || self.type == 'Header'"
// +kubebuilder:validation:XValidation:message="header must be specified for Header type",rule="self.type != 'Header' || has(self.header)"
type SessionPersistence struct {
	// AbsoluteTimeout defines the absolute timeout of the persistent
	// session. Once the AbsoluteTimeout duration has elapsed, the
	// session becomes invalid.
	//
	// Only cookie sessions with lifetimeType Permanent support this field, where it
	// sets the cookie lifetime. It has no effect for header sessions and for Session
	// cookies (the default lifetimeType), as the gateway does not track the session
	// lifetime separately from the cookie.
	//
	// +optional
	AbsoluteTimeout *gwv1.Duration `json:"absoluteTimeout,omitempty"`

	// Type defines the type of session persistence such as through
	// the use of a header or cookie. Defaults to cookie based session
	// persistence.
	//
	// +unionDiscriminator
	// +optional
	// +kubebuilder:default=Cookie
	Type *SessionPersistenceType `json:"type,omitempty"`

	// Cookie provides configuration settings that are specific
	// to cookie-based session persistence.
	//
	// +optional
	Cookie *SessionPersistenceCookieConfig `json:"cookie,omitempty"`

	// Header provides configuration settings that are specific
	// to header-based session persistence.
	//
	// +optional
	Header *SessionPersistenceHeaderConfig `json:"header,omitempty"`
}

// +kubebuilder:validation:Enum=Cookie;Header
type SessionPersistenceType string

const (
	// CookieBasedSessionPersistence specifies cookie-based session
	// persistence.
	CookieBasedSessionPersistence SessionPersistenceType = "Cookie"

	// HeaderBasedSessionPersistence specifies header-based session
	// persistence.
	HeaderBasedSessionPersistence SessionPersistenceType = "Header"
)

// SessionPersistenceCookieConfig defines the configuration for cookie-based session persistence.
type SessionPersistenceCookieConfig struct {
	// Name defines the name of the cookie used for session persistence.
	// If not specified, a unique cookie name is generated for each backend.
	// Users should avoid reusing cookie names to prevent unintended
	// consequences, such as rejection or unpredictable behavior. Avoid using the
	// same cookie name for backends in the same traffic split, as clients lose
	// their session whenever the split switches backends.
	//
	// +optional
	Name *CookieName `json:"name,omitempty"`

	// Path defines the cookie Path attribute. Defaults to "/".
	//
	// +optional
	// +kubebuilder:default="/"
	// +kubebuilder:validation:MaxLength=1024
	Path *string `json:"path,omitempty"`

	// LifetimeType specifies whether the cookie has a permanent or
	// session-based lifetime. A permanent cookie persists until its
	// specified expiry time, defined by the Expires or Max-Age cookie
	// attributes, while a session cookie is deleted when the current
	// session ends.
	//
	// When set to "Permanent", AbsoluteTimeout indicates the
	// cookie's lifetime via the Expires or Max-Age cookie attributes
	// and is required.
	//
	// When set to "Session", AbsoluteTimeout has no effect, as the
	// gateway does not track the session lifetime separately from
	// the cookie.
	//
	// Defaults to "Session".
	//
	// +optional
	// +kubebuilder:default=Session
	LifetimeType *CookieLifetimeType `json:"lifetimeType,omitempty"`
}

// CookieName is the name of a cookie. Cookie names and header names share the
// same RFC token character set (RFC 6265 defines cookie-name = token).
//
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=256
// +kubebuilder:validation:Pattern=`^[A-Za-z0-9!#$%&'*+\-.^_\x60|~]+$`
// +k8s:deepcopy-gen=false
type CookieName string

// +kubebuilder:validation:Enum=Permanent;Session
type CookieLifetimeType string

const (
	// SessionCookieLifetimeType specifies the type for a session
	// cookie.
	SessionCookieLifetimeType CookieLifetimeType = "Session"

	// PermanentCookieLifetimeType specifies the type for a permanent
	// cookie.
	PermanentCookieLifetimeType CookieLifetimeType = "Permanent"
)

// SessionPersistenceHeaderConfig defines the configuration for header-based session persistence.
type SessionPersistenceHeaderConfig struct {
	// Name defines the name of the header used for session persistence.
	// The client must include this header in subsequent requests to
	// maintain the session. Avoid using the same header name for backends in
	// the same traffic split, as clients lose their session whenever the split
	// switches backends.
	//
	// +required
	Name gwv1.HeaderName `json:"name"`
}

// Tunnel configures HTTP CONNECT tunneling through a forward proxy.
type Tunnel struct {
	// Proxy identifies the forward proxy that establishes the tunnel.
	// +required
	Proxy TunnelProxy `json:"proxy"`

	// Headers are sent only on CONNECT requests. Each requires a name and
	// exactly one of value or secretRef.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(h, has(h.name))",message="tunnel headers require a name"
	// +kubebuilder:validation:XValidation:rule="self.all(h, !has(h.name) || h.name.lowerAscii() != 'host')",message="tunnel headers cannot set Host"
	Headers []shared.HTTPHeader `json:"headers,omitempty"`
}

// TunnelProxy identifies the forward proxy for a tunnel.
type TunnelProxy struct {
	// BackendRef references the proxy Service or Backend. CONNECT uses that
	// backend's HTTP protocol.
	// +required
	// +kubebuilder:validation:XValidation:rule="(self.group == '' && self.kind == 'Service') || (self.group == 'gateway.kgateway.dev' && self.kind == 'Backend')",message="proxy backendRef must reference a Service or a Backend"
	BackendRef gwv1.BackendObjectReference `json:"backendRef"`
}

// CircuitBreakers contains the options to configure circuit breaker thresholds for the default priority.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/cluster/v3/circuit_breaker.proto) for more details.
// +kubebuilder:validation:AtLeastOneOf=maxConnections;maxPendingRequests;maxRequests;maxRetries
type CircuitBreakers struct {
	// MaxConnections is the maximum number of connections that will be made to
	// the upstream cluster. If not specified, defaults to 1024.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxConnections *int32 `json:"maxConnections,omitempty"`

	// MaxPendingRequests is the maximum number of pending requests that are
	// allowed to the upstream cluster. If not specified, defaults to 1024.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxPendingRequests *int32 `json:"maxPendingRequests,omitempty"`

	// MaxRequests is the maximum number of parallel requests that are allowed
	// to the upstream cluster. If not specified, defaults to 1024.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxRequests *int32 `json:"maxRequests,omitempty"`

	// MaxRetries is the maximum number of parallel retries that are allowed
	// to the upstream cluster. If not specified, defaults to 3.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxRetries *int32 `json:"maxRetries,omitempty"`

	// TrackRemaining controls whether Envoy tracks the remaining resource
	// gauges for this circuit breaker threshold group. When enabled, the
	// remaining_cx, remaining_pending, remaining_rq, and remaining_retries
	// statistics are populated. Enabling this has a performance cost.
	// If not specified, defaults to false.
	// +optional
	TrackRemaining *bool `json:"trackRemaining,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!(has(self.jitter) && has(self.refreshRate)) || duration(self.jitter) <= duration(self.refreshRate)",message="jitter must be less than or equal to refreshRate"
type DNS struct {
	// RefreshRate controls how frequently Envoy polls DNS for this backend's hostnames.
	//
	// Must be greater than 1ms. If unset, Envoy's default of 5s is used.
	// When Envoy respects DNS TTLs, lower TTL values effectively override this setting,
	// so RefreshRate acts as the maximum polling interval.
	// Recommended value for large-scale deployments is 60s or higher.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('1ms')",message="refreshRate must be greater than 1ms"
	RefreshRate *metav1.Duration `json:"refreshRate,omitempty"`

	// Jitter adds a random delay of up to this duration before each DNS refresh,
	// spreading query load over time and helping prevent thundering-herd spikes.
	// Must be less than or equal to refreshRate when both are set.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	Jitter *metav1.Duration `json:"jitter,omitempty"`

	// RespectTTL instructs Envoy to honor TTL values returned by DNS responses.
	// When enabled, TTLs lower than RefreshRate effectively become the refresh interval.
	// +optional
	RespectTTL *bool `json:"respectTTL,omitempty"`

	// LookupFamily selects the address families used to resolve this backend's
	// hostnames. It applies only to backends resolved through DNS, such as a
	// Backend with a hostname, and has no effect on Kubernetes Services. When
	// omitted, KGW_DNS_LOOKUP_FAMILY applies; its default, V4_PREFERRED, is
	// equivalent to IPv4Preferred.
	//
	// For backends reached through DNS64/NAT64 without IPv4 egress, use IPv6Only
	// or IPv6Preferred so Envoy can use synthesized AAAA records. IPv4Preferred
	// selects IPv4 addresses when available, even if those addresses are
	// unreachable, so a cluster that reaches all IPv4 destinations this way should
	// change KGW_DNS_LOOKUP_FAMILY rather than override each backend.
	//
	// Amazon EKS IPv6 clusters using the Amazon VPC CNI provide IPv4 egress
	// through a host-local IPv4 address and node SNAT, so the default reaches
	// IPv4-only backends without an override.
	//
	// IPv6Preferred and IPv4Preferred fall back only when DNS returns no addresses
	// for the preferred family, not when a connection fails. All returns both
	// families, and for most backends each address becomes a separate endpoint,
	// so requests sent to an unreachable family fail rather than fall back.
	//
	// Note: This feature is experimental and subject to breaking changes in future releases.
	// +optional
	LookupFamily *DnsLookupFamily `json:"lookupFamily,omitempty"`
}

// DnsLookupFamily selects the address families Envoy resolves for a DNS backend.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/cluster/v3/cluster.proto#enum-config-cluster-v3-cluster-dnslookupfamily) for more details.
// +kubebuilder:validation:Enum=IPv4Preferred;IPv4Only;IPv6Only;IPv6Preferred;All
type DnsLookupFamily string

const (
	// DnsLookupFamilyIPv4Preferred resolves both families and prefers IPv4, falling
	// back to IPv6 when no IPv4 address is returned. This is kgateway's default.
	// Equivalent to the V4_PREFERRED value of the KGW_DNS_LOOKUP_FAMILY setting.
	DnsLookupFamilyIPv4Preferred DnsLookupFamily = "IPv4Preferred"
	// DnsLookupFamilyIPv4Only resolves only IPv4 addresses.
	DnsLookupFamilyIPv4Only DnsLookupFamily = "IPv4Only"
	// DnsLookupFamilyIPv6Only resolves only IPv6 addresses.
	DnsLookupFamilyIPv6Only DnsLookupFamily = "IPv6Only"
	// DnsLookupFamilyIPv6Preferred resolves both families and prefers IPv6, falling
	// back to IPv4 when no IPv6 address is returned. Equivalent to the AUTO value
	// of the KGW_DNS_LOOKUP_FAMILY setting, which is also Envoy's own default.
	DnsLookupFamilyIPv6Preferred DnsLookupFamily = "IPv6Preferred"
	// DnsLookupFamilyAll resolves both families and returns every address. Only
	// backends that keep all addresses in a single endpoint use happy eyeballs;
	// for others, each address is load-balanced as a separate endpoint.
	DnsLookupFamilyAll DnsLookupFamily = "All"
)

// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-http1protocoloptions) for more details.
type Http1ProtocolOptions struct {
	// Enables trailers for HTTP/1. By default the HTTP/1 codec drops proxied trailers.
	// Note: Trailers must also be enabled at the gateway level in order for this option to take effect
	// +optional
	EnableTrailers *bool `json:"enableTrailers,omitempty"`

	// PreserveHttp1HeaderCase determines whether to preserve the case of HTTP1 response headers.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_conn_man/header_casing
	// +optional
	PreserveHttp1HeaderCase *bool `json:"preserveHttp1HeaderCase,omitempty"`

	// Allows invalid HTTP messaging. When this option is false, then Envoy will terminate
	// HTTP/1.1 connections upon receiving an invalid HTTP message. However,
	// when this option is true, then Envoy will leave the HTTP/1.1 connection
	// open where possible.
	// +optional
	OverrideStreamErrorOnInvalidHttpMessage *bool `json:"overrideStreamErrorOnInvalidHttpMessage,omitempty"`
}

// CommonHttpProtocolOptions are options that are applicable to both HTTP1 and HTTP2 requests.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-httpprotocoloptions) for more details.
type CommonHttpProtocolOptions struct {
	// The idle timeout for connections. The idle timeout is defined as the
	// period in which there are no active requests. When the
	// idle timeout is reached the connection will be closed. If the connection is an HTTP/2
	// downstream connection a drain sequence will occur prior to closing the connection.
	// Note that request based timeouts mean that HTTP/2 PINGs will not keep the connection alive.
	// If not specified, this defaults to 1 hour. To disable idle timeouts explicitly set this to 0.
	//	Disabling this timeout has a highly likelihood of yielding connection leaks due to lost TCP
	//	FIN packets, etc.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	IdleTimeout *metav1.Duration `json:"idleTimeout,omitempty"`

	// MaxConnectionDuration is the maximum duration of a connection, measured from
	// when the connection was established. When this duration is reached, Envoy starts
	// the drain sequence. If unset, there is no maximum connection duration.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-field-config-core-v3-httpprotocoloptions-max-connection-duration
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	MaxConnectionDuration *metav1.Duration `json:"maxConnectionDuration,omitempty"`

	// Specifies the maximum number of response headers that the upstream connection will accept
	// from the backend. Must be at least 1. If not specified, the default of 100 is used.
	// To configure the maximum number of headers accepted in downstream requests, use
	// ListenerPolicy.spec.default.httpSettings.maxHeadersCount.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxHeadersCount *int32 `json:"maxHeadersCount,omitempty"`

	// Total duration to keep alive an HTTP request/response stream. If the time limit is reached the stream will be
	// reset independent of any other timeouts. If not specified, this value is not set.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	MaxStreamDuration *metav1.Duration `json:"maxStreamDuration,omitempty"`

	// Maximum requests for a single upstream connection.
	// If set to 0 or unspecified, defaults to unlimited.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxRequestsPerConnection *int32 `json:"maxRequestsPerConnection,omitempty"`
}
type Http2ProtocolOptions struct {
	// InitialStreamWindowSize is the initial window size for the stream.
	// Valid values range from 65535 (2^16 - 1, HTTP/2 default) to 2147483647 (2^31 - 1, HTTP/2 maximum).
	// Defaults to 16777216 (16 * 1024 * 1024).
	// Values can be specified with units like "64Ki".
	// +optional
	// +kubebuilder:validation:XValidation:message="InitialStreamWindowSize must be between 65535 and 2147483647 bytes (inclusive)",rule="(type(self) == int && int(self) >= 65535 && int(self) <= 2147483647) || (type(self) == string && quantity(self).isGreaterThan(quantity('65534')) && quantity(self).isLessThan(quantity('2147483648')))"
	InitialStreamWindowSize *resource.Quantity `json:"initialStreamWindowSize,omitempty"`

	// InitialConnectionWindowSize is similar to InitialStreamWindowSize, but for the connection level.
	// Same range as InitialStreamWindowSize. Defaults to 25165824 (24 * 1024 * 1024).
	// Values can be specified with units like "64Ki".
	// +optional
	// +kubebuilder:validation:XValidation:message="InitialConnectionWindowSize must be between 65535 and 2147483647 bytes (inclusive)",rule="(type(self) == int && int(self) >= 65535 && int(self) <= 2147483647) || (type(self) == string && quantity(self).isGreaterThan(quantity('65534')) && quantity(self).isLessThan(quantity('2147483648')))"
	InitialConnectionWindowSize *resource.Quantity `json:"initialConnectionWindowSize,omitempty"`

	// The maximum number of concurrent streams that the connection can have.
	// Envoy defaults to 1024.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2147483647
	MaxConcurrentStreams *int32 `json:"maxConcurrentStreams,omitempty"`

	// Allows invalid HTTP messaging and headers. When disabled (default), then
	// the whole HTTP/2 connection is terminated upon receiving invalid HEADERS frame.
	// When enabled, only the offending stream is terminated.
	// +optional
	OverrideStreamErrorOnInvalidHttpMessage *bool `json:"overrideStreamErrorOnInvalidHttpMessage,omitempty"`

	// ConnectionKeepalive enables HTTP/2 keepalive PINGs on upstream connections,
	// actively detecting half-dead connections: if a PING is not acknowledged
	// within the timeout, the connection is closed.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-keepalivesettings) for more details.
	// +optional
	ConnectionKeepalive *ConnectionKeepalive `json:"connectionKeepalive,omitempty"`
}

// ConnectionKeepalive configures HTTP/2 keepalive PINGs for upstream connections.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-keepalivesettings) for more details.
type ConnectionKeepalive struct {
	// Timeout after which the connection is closed if no response to a keepalive
	// PING is received. A PING response is considered received if any frame
	// arrives on the connection while the PING is outstanding.
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="timeout must be at least 1ms"
	// +required
	Timeout metav1.Duration `json:"timeout"`

	// Interval between keepalive PINGs. If unset, PINGs are only sent when
	// triggered by ConnectionIdleInterval.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="interval must be at least 1ms"
	Interval *metav1.Duration `json:"interval,omitempty"`

	// If set, a PING is sent before dispatching new streams on a connection that
	// has been idle for at least this duration, verifying the connection is
	// still alive before reusing it.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="connectionIdleInterval must be at least 1ms"
	ConnectionIdleInterval *metav1.Duration `json:"connectionIdleInterval,omitempty"`
}

// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/address.proto#envoy-v3-api-msg-config-core-v3-tcpkeepalive) for more details.
type TCPKeepalive struct {
	// Maximum number of keep-alive probes to send before dropping the connection.
	// +optional
	// +kubebuilder:validation:Minimum=0
	KeepAliveProbes *int32 `json:"keepAliveProbes,omitempty"`

	// The number of seconds a connection needs to be idle before keep-alive probes start being sent.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="keepAliveTime must be at least 1 second"
	KeepAliveTime *metav1.Duration `json:"keepAliveTime,omitempty"`

	// The number of seconds between keep-alive probes.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="keepAliveInterval must be at least 1 second"
	KeepAliveInterval *metav1.Duration `json:"keepAliveInterval,omitempty"`
}

// TLS configures TLS origination to the backend.
//
// Exactly one trust source must be set: secretRef, files, wellKnownCACertificates,
// or insecureSkipVerify. To validate the backend against the system CA certificates,
// set wellKnownCACertificates to System.
//
// +kubebuilder:validation:ExactlyOneOf=secretRef;files;insecureSkipVerify;wellKnownCACertificates
// +kubebuilder:validation:XValidation:rule="!(has(self.autoSniSanValidation) && has(self.verifySubjectAltNames) && size(self.verifySubjectAltNames) > 0)",message="autoSniSanValidation and verifySubjectAltNames are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!(has(self.autoSniSanValidation) && has(self.insecureSkipVerify))",message="autoSniSanValidation cannot be combined with insecureSkipVerify"
// +kubebuilder:validation:XValidation:rule="!has(self.autoSniSanValidation) || has(self.sni) || (has(self.autoHostSni) && self.autoHostSni) || has(self.autoSni)",message="autoSniSanValidation requires sni, autoHostSni or autoSni"
type TLS struct {
	// Reference to a Secret. If namespace is omitted, the Secret is looked up in the
	// namespace of the policy. A Secret in another namespace requires a ReferenceGrant in
	// that namespace that allows references from this BackendConfigPolicy's namespace.
	// The following data keys are read:
	//   - tls.crt: the client certificate chain, used for mTLS.
	//   - tls.key: the client private key, used for mTLS.
	//   - ca.crt: the root CA used to validate the backend's certificate. If omitted, the
	//     backend's certificate is not verified, and verifySubjectAltNames cannot be used.
	// tls.crt and tls.key must be set together or both omitted. Other keys are ignored.
	// +optional
	SecretRef *gwv1.SecretObjectReference `json:"secretRef,omitempty"`

	// File paths to certificates local to the proxy.
	// +optional
	Files *TLSFiles `json:"files,omitempty"`

	// WellKnownCACertificates specifies whether to use a well-known set of CA
	// certificates for validating the backend's certificate chain. Currently,
	// only the system certificate pool is supported via SDS.
	// When verifySubjectAltNames is empty, the certificate must also be valid for
	// the SNI sent: sni, the host's hostname with autoHostSni, or the request's host
	// with autoSni.
	// WARNING: If no SNI is sent and verifySubjectAltNames is not set, only the
	// certificate chain is checked, so any certificate issued by a publicly trusted
	// CA is accepted, whatever name it was issued for. Dynamic forward proxy backends
	// are the exception: they always check the certificate against the request's host.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == 'System'",message="wellKnownCACertificates only supports System"
	WellKnownCACertificates *gwv1.WellKnownCACertificatesType `json:"wellKnownCACertificates,omitempty"`

	// InsecureSkipVerify originates TLS but skips verification of the backend's certificate.
	// It can only be set to true; leave it unset to verify the backend's certificate.
	// WARNING: This is an insecure option that should only be used if the risks are understood.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self",message="insecureSkipVerify can only be set to true; remove it to verify the backend certificate"
	InsecureSkipVerify *bool `json:"insecureSkipVerify,omitempty"`

	// Sni is the server name sent in the TLS handshake (Server Name Indication).
	// When wellKnownCACertificates is System and verifySubjectAltNames is empty,
	// the backend's certificate must also be valid for this name.
	// For dynamic forward proxy backends, the request's host is sent and checked instead.
	// When autoHostSni or autoSni is set, sni is the fallback for connections
	// that have no other name to send.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Sni *string `json:"sni,omitempty"`

	// AutoHostSni sends each backend host's hostname as the SNI, instead of sni.
	// The hosts of a Static Backend, including the hosts that a priorityGroups
	// Backend gathers from the Static Backends it references, have the hostname
	// they are configured with, so each host, and each health check of that host,
	// is sent its own name. A host with no hostname, such as a Service endpoint,
	// is sent sni; if sni is not set either, no SNI is sent and the certificate is
	// not checked against a name, so set sni as the fallback for such hosts.
	// A host configured by IP address is sent that address; when the certificate is
	// checked against the SNI sent, the check is for a DNS name, so it fails for
	// such a host.
	// autoSni takes precedence for requests.
	// When wellKnownCACertificates is System and verifySubjectAltNames is empty,
	// the backend's certificate must be valid for the name sent.
	// +optional
	AutoHostSni *bool `json:"autoHostSni,omitempty"`

	// AutoSni sends the request's host (the Host or :authority header), or the
	// value of the header it names, as the SNI on new connections to the backend.
	// It applies to HTTP traffic only, and takes precedence over autoHostSni and sni.
	// Health checks have no request, so they are sent the host's hostname with
	// autoHostSni, or sni.
	// It is part of this policy's TLS config, so it is not applied when a
	// BackendTLSPolicy is attached to the same backend.
	// When wellKnownCACertificates is System and verifySubjectAltNames is empty,
	// the backend's certificate must be valid for the name sent.
	// +optional
	AutoSni *AutoSni `json:"autoSni,omitempty"`

	// AutoSniSanValidation checks that the backend's certificate is valid for the
	// SNI sent: the host's hostname with autoHostSni, the request's host with
	// autoSni, or sni. It can only be set to true, requires one of sni, autoHostSni
	// or autoSni, and cannot be combined with verifySubjectAltNames.
	// A connection that is sent no SNI (a host with no hostname under autoHostSni
	// when sni is not set) is not checked against a name.
	// When using secretRef or files, a root CA (ca.crt or rootCA) must be provided.
	// When wellKnownCACertificates is System and verifySubjectAltNames is empty,
	// this check is always made.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self",message="autoSniSanValidation can only be set to true"
	AutoSniSanValidation *bool `json:"autoSniSanValidation,omitempty"`

	// Verify that the Subject Alternative Name in the peer certificate is one of the specified values.
	// When using secretRef or files, a root CA (ca.crt or rootCA) must be provided if this option is used.
	// When validating against the system CA certificates and this is empty, the certificate must be valid
	// for the SNI sent.
	// +optional
	VerifySubjectAltNames []string `json:"verifySubjectAltNames,omitempty"`

	// General TLS parameters. See the [envoy docs](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/transport_sockets/tls/v3/common.proto#extensions-transport-sockets-tls-v3-tlsparameters)
	// for more information on the meaning of these values.
	// +optional
	Parameters *TLSParameters `json:"parameters,omitempty"`

	// Set Application Level Protocol Negotiation
	// If empty, defaults to ["h2", "http/1.1"].
	// +optional
	AlpnProtocols []string `json:"alpnProtocols,omitempty"`

	// Allow Tls renegotiation, the default value is false.
	// TLS renegotiation is considered insecure and shouldn't be used unless absolutely necessary.
	// +optional
	AllowRenegotiation *bool `json:"allowRenegotiation,omitempty"`

	// If the TLS config has the tls cert and key provided, kgateway uses it to perform mTLS by default.
	// Set simpleTLS to true to disable mTLS in favor of server-only TLS (one-way TLS), even if kgateway has the client cert.
	// If unset, defaults to false.
	// +optional
	SimpleTLS *bool `json:"simpleTLS,omitempty"`
}

// AutoSni sets the SNI of new connections to the backend from the request.
type AutoSni struct {
	// Header names the request header whose value is sent as the SNI.
	// If unset, or if the request has no such header or it is empty, the
	// request's host (the Host or :authority header) is sent.
	// +optional
	Header *gwv1.HeaderName `json:"header,omitempty"`
}

// TLSVersion defines the TLS version.
// +kubebuilder:validation:Enum=AUTO;"1.0";"1.1";"1.2";"1.3"
type TLSVersion string

const (
	TLSVersionAUTO TLSVersion = "AUTO"
	TLSVersion1_0  TLSVersion = "1.0"
	TLSVersion1_1  TLSVersion = "1.1"
	TLSVersion1_2  TLSVersion = "1.2"
	TLSVersion1_3  TLSVersion = "1.3"
)

type TLSParameters struct {
	// Minimum TLS version.
	// +optional
	MinVersion *TLSVersion `json:"minVersion,omitempty"`

	// Maximum TLS version.
	// +optional
	MaxVersion *TLSVersion `json:"maxVersion,omitempty"`

	// +optional
	CipherSuites []string `json:"cipherSuites,omitempty"`

	// +optional
	EcdhCurves []string `json:"ecdhCurves,omitempty"`

	// +optional
	SignatureAlgorithms []string `json:"signatureAlgorithms,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="has(self.tlsCertificate) || has(self.tlsKey) || has(self.rootCA)",message="At least one of tlsCertificate, tlsKey, or rootCA must be set in TLSFiles"
type TLSFiles struct {
	// +optional
	// +kubebuilder:validation:MinLength=1
	TLSCertificate *string `json:"tlsCertificate,omitempty"`

	// +optional
	// +kubebuilder:validation:MinLength=1
	TLSKey *string `json:"tlsKey,omitempty"`

	// +optional
	// +kubebuilder:validation:MinLength=1
	RootCA *string `json:"rootCA,omitempty"`
}

// +kubebuilder:validation:ExactlyOneOf=leastRequest;roundRobin;ringHash;maglev;random
// +kubebuilder:validation:XValidation:rule="!(has(self.localityType) && has(self.zoneAware))",message="localityType and zoneAware are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!((has(self.ringHash) || has(self.maglev)) && has(self.zoneAware))",message="zoneAware is not supported with ringHash or maglev load balancers"
type LoadBalancer struct {
	// HealthyPanicThreshold configures envoy's panic threshold percentage between 0-100. Once the number of non-healthy hosts
	// reaches this percentage, envoy disregards health information.
	// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/load_balancing/panic_threshold.html).
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	HealthyPanicThreshold *int32 `json:"healthyPanicThreshold,omitempty"`

	// This allows batch updates of endpoints health/weight/metadata that happen during a time window.
	// this help lower cpu usage when endpoint change rate is high. defaults to 1 second.
	// Set to 0 to disable and have changes applied immediately.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	UpdateMergeWindow *metav1.Duration `json:"updateMergeWindow,omitempty"`

	// LeastRequest configures the least request load balancer type.
	// +optional
	LeastRequest *LoadBalancerLeastRequestConfig `json:"leastRequest,omitempty"`

	// RoundRobin configures the round robin load balancer type.
	// +optional
	RoundRobin *LoadBalancerRoundRobinConfig `json:"roundRobin,omitempty"`

	// RingHash configures the ring hash load balancer type.
	// +optional
	RingHash *LoadBalancerRingHashConfig `json:"ringHash,omitempty"`

	// Maglev configures the maglev load balancer type.
	// +optional
	Maglev *LoadBalancerMaglevConfig `json:"maglev,omitempty"`

	// Random configures the random load balancer type.
	// +optional
	Random *LoadBalancerRandomConfig `json:"random,omitempty"`

	// LocalityType specifies the locality config type to use.
	// See https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/load_balancing_policies/common/v3/common.proto#envoy-v3-api-msg-extensions-load-balancing-policies-common-v3-localitylbconfig
	// +optional
	// +kubebuilder:validation:Enum=WeightedLb
	LocalityType *LocalityType `json:"localityType,omitempty"`

	// ZoneAware configures zone-aware routing behavior for the load balancer.
	// When enabled, traffic is preferentially routed to endpoints in the same
	// availability zone as the Envoy proxy.
	// This is mutually exclusive with localityType.
	//
	// Note: This feature is experimental and subject to breaking changes in future releases.
	// +optional
	ZoneAware *ZoneAwareLoadBalancer `json:"zoneAware,omitempty"`

	// If set to true, the load balancer will drain connections when the host set changes.
	//
	// Ring Hash or Maglev can be used to ensure that clients with the same key
	// are routed to the same upstream host.
	// Distruptions can cause new connections with the same key as existing connections
	// to be routed to different hosts.
	// Enabling this feature will cause the load balancer to drain existing connections
	// when the host set changes, ensuring that new connections with the same key are
	// consistently routed to the same host.
	// Connections are not immediately closed, but are allowed to drain
	// before being closed.
	// +optional
	CloseConnectionsOnHostSetChange *bool `json:"closeConnectionsOnHostSetChange,omitempty"`
}

// LoadBalancerLeastRequestConfig configures the least request load balancer type.
type LoadBalancerLeastRequestConfig struct {
	// How many choices to take into account.
	// Defaults to 2. Must be at least 2.
	// +optional
	// +kubebuilder:default=2
	// +kubebuilder:validation:Minimum=2
	ChoiceCount int32 `json:"choiceCount,omitempty"`

	// SlowStart configures the slow start configuration for the load balancer.
	// +optional
	SlowStart *SlowStart `json:"slowStart,omitempty"`
}

// LoadBalancerRoundRobinConfig configures the round robin load balancer type.
type LoadBalancerRoundRobinConfig struct {
	// SlowStart configures the slow start configuration for the load balancer.
	// +optional
	SlowStart *SlowStart `json:"slowStart,omitempty"`
}

// LoadBalancerRingHashConfig configures the ring hash load balancer type.
// +kubebuilder:validation:XValidation:rule="(has(self.minimumRingSize) ? self.minimumRingSize : 1024) <= (has(self.maximumRingSize) ? self.maximumRingSize : 8388608)",message="minimumRingSize (default 1024) must be less than or equal to maximumRingSize (default 8388608)"
type LoadBalancerRingHashConfig struct {
	// MinimumRingSize is the minimum size of the ring. Must be between 1 and 8388608.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=8388608
	MinimumRingSize *int64 `json:"minimumRingSize,omitempty"`

	// MaximumRingSize is the maximum size of the ring. Must be at most 8388608, and at least
	// minimumRingSize (default 1024).
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8388608
	MaximumRingSize *int64 `json:"maximumRingSize,omitempty"`

	// UseHostnameForHashing specifies whether to use the hostname instead of the resolved IP address for hashing.
	// Defaults to false.
	// +optional
	UseHostnameForHashing *bool `json:"useHostnameForHashing,omitempty"`

	// HashPolicies specifies the hash policies for hashing load balancers (RingHash, Maglev).
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	HashPolicies []HashPolicy `json:"hashPolicies,omitempty"`
}

type LoadBalancerMaglevConfig struct {
	// UseHostnameForHashing specifies whether to use the hostname instead of the resolved IP address for hashing.
	// Defaults to false.
	// +optional
	UseHostnameForHashing *bool `json:"useHostnameForHashing,omitempty"`

	// HashPolicies specifies the hash policies for hashing load balancers (RingHash, Maglev).
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	HashPolicies []HashPolicy `json:"hashPolicies,omitempty"`
}

type (
	LoadBalancerRandomConfig struct{}
	SlowStart                struct {
		// Represents the size of slow start window.
		// If set, the newly created host remains in slow start mode starting from its creation time
		// for the duration of slow start window.
		// +optional
		// +kubebuilder:validation:Type=string
		// +kubebuilder:validation:MaxLength=32
		// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
		Window *metav1.Duration `json:"window,omitempty"`

		// This parameter controls the speed of traffic increase over the slow start window. Defaults to 1.0,
		// so that endpoint would get linearly increasing amount of traffic.
		// When increasing the value for this parameter, the speed of traffic ramp-up increases non-linearly.
		// The value of aggression parameter should be greater than 0.0.
		// By tuning the parameter, is possible to achieve polynomial or exponential shape of ramp-up curve.
		//
		// During slow start window, effective weight of an endpoint would be scaled with time factor and aggression:
		// `new_weight = weight * max(min_weight_percent, time_factor ^ (1 / aggression))`,
		// where `time_factor=(time_since_start_seconds / slow_start_time_seconds)`.
		//
		// As time progresses, more and more traffic would be sent to endpoint, which is in slow start window.
		// Once host exits slow start, time_factor and aggression no longer affect its weight.
		// +optional
		// +kubebuilder:validation:XValidation:rule="(self.matches('^-?(?:[0-9]+(?:\\\\.[0-9]*)?|\\\\.[0-9]+)$') && double(self) > 0.0)",message="Aggression, if specified, must be a string representing a number greater than 0.0"
		Aggression *string `json:"aggression,omitempty"`

		// Minimum weight percentage of an endpoint during slow start.
		// +optional
		// +kubebuilder:validation:Minimum=0
		// +kubebuilder:validation:Maximum=100
		MinWeightPercent *int32 `json:"minWeightPercent,omitempty"`
	}
)

type LocalityType string

const (
	// https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/load_balancing/locality_weight#locality-weighted-load-balancing
	// Locality weighted load balancing enables weighting assignments across different zones and geographical locations by using explicit weights.
	// This field is required to enable locality weighted load balancing.
	LocalityConfigTypeWeightedLb LocalityType = "WeightedLb"
)

// ZoneAwareLoadBalancer configures zone-aware routing behavior.
// Currently, preferLocal must be specified.
//
// Note: This struct is part of an experimental API and subject to breaking changes in future releases.
//
// +kubebuilder:validation:AtLeastOneOf=preferLocal
type ZoneAwareLoadBalancer struct {
	// PreferLocal enables Envoy's zone-aware routing which prefers sending traffic
	// to local zone endpoints while maintaining overall traffic balance across zones.
	// On Kubernetes 1.35+, the zone is automatically derived from node label.
	// The KGATEWAY_NODE_* environment variables on the proxy pod can be set as an explicit override.
	// See https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/load_balancing/zone_aware
	// +optional
	PreferLocal *ZoneAwarePreferLocal `json:"preferLocal,omitempty"`
}

// ZoneAwarePreferLocal configures Envoy's native zone-aware routing.
// Envoy will prefer sending traffic to endpoints in the same zone as the proxy,
// while still maintaining rough request balance across all upstream hosts.
//
// Note: This struct is part of an experimental API and subject to breaking changes in future releases.
type ZoneAwarePreferLocal struct {
	// Force enables Envoy forced zone-local routing. Envoy routes to same-zone
	// endpoints while the local endpoint threshold is met. If there are not enough
	// local endpoints, traffic falls back to standard zone-aware routing behavior.
	// +optional
	Force *ZoneAwareForce `json:"force,omitempty"`

	// MinEndpointsThreshold is the minimum number of total endpoints in the cluster
	// that must exist for zone-aware routing to be enabled. If the total number
	// of endpoints is below this threshold, zone-aware routing is disabled.
	// This maps to Envoy's min_cluster_size setting.
	// Defaults to 6.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=6
	MinEndpointsThreshold *uint64 `json:"minEndpointsThreshold,omitempty"`

	// RoutingEnabled is the percentage of requests for which Envoy applies
	// zone-aware routing once the minEndpointsThreshold is met.
	// Defaults to 100.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=100
	RoutingEnabled *int32 `json:"routingEnabled,omitempty"`
}

// ZoneAwareForce configures Envoy forceLocalZone behavior.
//
// Note: This struct is part of an experimental API and subject to breaking changes in future releases.
type ZoneAwareForce struct {
	// MinEndpointsInZoneThreshold is the minimum number of endpoints that must
	// exist in the local zone for forced zone-local routing to be active.
	// If the local zone has fewer endpoints than this threshold, the system
	// falls back to standard zone-aware routing behavior.
	// Defaults to 1.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=4294967295
	// +kubebuilder:validation:Format=uint32
	// +kubebuilder:default=1
	MinEndpointsInZoneThreshold *uint32 `json:"minEndpointsInZoneThreshold,omitempty"`
}

// HealthCheck contains the options to configure the health check.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/health_check.proto) for more details.

// +kubebuilder:validation:XValidation:rule="[has(self.http), has(self.grpc), has(self.tcp)].filter(x, x).size() == 1",message="exactly one of http, grpc, or tcp must be set"
type HealthCheck struct {
	// Timeout is time to wait for a health check response. If the timeout is reached the
	// health check attempt will be considered a failure. Must be at least 1ms.
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="must be at least 1ms"
	Timeout metav1.Duration `json:"timeout"`

	// Interval is the time between health checks after the backend receives its first request.
	// Must be at least 1ms.
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="must be at least 1ms"
	Interval metav1.Duration `json:"interval"`

	// NoTrafficInterval is the time between health checks before the backend receives
	// its first request. If unset, uses Envoy's default of 60 seconds.
	// Must be at least 1ms.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="noTrafficInterval must be at least 1ms"
	NoTrafficInterval *metav1.Duration `json:"noTrafficInterval,omitempty"`

	// UnhealthyThreshold is the number of consecutive failed health checks that will be considered
	// unhealthy.
	// Note that for HTTP health checks, if a host responds with a code not in ExpectedStatuses or RetriableStatuses,
	// this threshold is ignored and the host is considered immediately unhealthy.
	// +required
	// +kubebuilder:validation:Minimum=0
	UnhealthyThreshold int32 `json:"unhealthyThreshold"`

	// HealthyThreshold is the number of healthy health checks required before a host is marked
	// healthy. Note that during startup, only a single successful health check is
	// required to mark a host healthy.
	// +required
	// +kubebuilder:validation:Minimum=0
	HealthyThreshold int32 `json:"healthyThreshold"`

	// Http contains the options to configure the HTTP health check.
	// +optional
	Http *HealthCheckHttp `json:"http,omitempty"`

	// Grpc contains the options to configure the gRPC health check.
	// +optional
	Grpc *HealthCheckGrpc `json:"grpc,omitempty"`

	// Tcp contains the options to configure the TCP health check. An empty
	// object (`tcp: {}`) configures a connect-only check: the host is healthy
	// when a TCP connection to it succeeds.
	// +optional
	Tcp *HealthCheckTcp `json:"tcp,omitempty"`
}

type HealthCheckHttp struct {
	// Host is the value of the host header in the HTTP health check request. If
	// unset, the name of the cluster this health check is associated
	// with will be used.
	// +optional
	Host *string `json:"host,omitempty"`

	// Path is the HTTP path requested.
	// +required
	Path string `json:"path"`

	// Method is the HTTP method to use.
	// If unset, GET is used.
	// +optional
	// +kubebuilder:validation:Enum=GET;HEAD;POST;PUT;DELETE;OPTIONS;TRACE;PATCH
	Method *string `json:"method,omitempty"`
}

type HealthCheckGrpc struct {
	// ServiceName is the optional name of the service to check.
	// +optional
	ServiceName *string `json:"serviceName,omitempty"`

	// Authority is the authority header used to make the gRPC health check request.
	// If unset, the name of the cluster this health check is associated
	// with will be used.
	// +optional
	Authority *string `json:"authority,omitempty"`
}

// HealthCheckTcp contains the options to configure a TCP health check.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/health_check.proto#config-core-v3-healthcheck-tcphealthcheck) for more details.
type HealthCheckTcp struct {
	// Send is the payload written to the backend once the connection is
	// established. If unset, nothing is sent. Send only takes effect when
	// Receive is set: without Receive the check passes as soon as the
	// connection is established.
	// +optional
	Send *HealthCheckPayload `json:"send,omitempty"`

	// Receive lists the payloads the backend response must contain for the
	// host to be considered healthy. Each payload must be found in the
	// response, in the order listed, but not necessarily contiguously.
	// If empty, the check is connect-only: the host is healthy as soon as a
	// connection is established, and Send is not used.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	Receive []HealthCheckPayload `json:"receive,omitempty"`
}

// HealthCheckPayload is a payload sent or expected by a TCP health check.
// Exactly one of Text or Hex must be set.
// +kubebuilder:validation:XValidation:rule="has(self.text) != has(self.hex)",message="exactly one of text or hex must be set"
type HealthCheckPayload struct {
	// Text is a payload given as plain text. It is sent or matched as its
	// raw UTF-8 bytes, for example `PING` for a line-based protocol.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=4096
	Text *string `json:"text,omitempty"`

	// Hex is a payload given as a hex-encoded byte string, for example
	// `000000FF`. Use it for binary protocols.
	// +optional
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=8192
	// +kubebuilder:validation:Pattern=`^([0-9a-fA-F]{2})+$`
	Hex *string `json:"hex,omitempty"`
}

// OutlierDetection contains the options to configure passive health checks.
// See [Envoy documentation](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/outlier#outlier-detection) for more details.

type OutlierDetection struct {
	// The number of consecutive server-side error responses (for HTTP traffic,
	// 5xx responses; for TCP traffic, connection failures; etc.) before an
	// ejection occurs. Defaults to 5. If this is zero, consecutive 5xx passive
	// health checks will be disabled. In the future, other types of passive
	// health checking might be added, but none will be enabled by default.
	// +optional
	// +kubebuilder:default=5
	// +kubebuilder:validation:Minimum=0
	Consecutive5xx *int32 `json:"consecutive5xx,omitempty"`

	// The percentage chance that a host is ejected when an outlier status is
	// detected through consecutive 5xx responses. This setting can be used to
	// disable ejection or to ramp it up slowly. Defaults to 100.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	EnforcingConsecutive5xx *int32 `json:"enforcingConsecutive5xx,omitempty"`

	// The number of consecutive gateway failures (502, 503 and 504 status
	// codes) before a host is ejected. When set, ejection is always enforced.
	// When unset, consecutive gateway failure ejection is disabled.
	// +optional
	// +kubebuilder:validation:Minimum=1
	ConsecutiveGatewayFailure *int32 `json:"consecutiveGatewayFailure,omitempty"`

	// Determines whether to distinguish locally originated failures from
	// externally generated errors. When true, consecutiveLocalOriginFailure and
	// enforcingConsecutiveLocalOriginFailure are used for locally originated
	// failures. Defaults to false.
	// +optional
	SplitExternalLocalOriginErrors *bool `json:"splitExternalLocalOriginErrors,omitempty"`

	// The number of consecutive locally originated failures before an ejection
	// occurs. Defaults to 5. This setting takes effect only when
	// splitExternalLocalOriginErrors is true. If this is zero, consecutive local
	// origin failure ejection is disabled.
	// +optional
	// +kubebuilder:validation:Minimum=0
	ConsecutiveLocalOriginFailure *int32 `json:"consecutiveLocalOriginFailure,omitempty"`

	// The percentage chance that a host is ejected when an outlier status is
	// detected through consecutive locally originated failures. This setting can
	// be used to disable ejection or to ramp it up slowly. Defaults to 100 and
	// takes effect only when splitExternalLocalOriginErrors is true.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	EnforcingConsecutiveLocalOriginFailure *int32 `json:"enforcingConsecutiveLocalOriginFailure,omitempty"`

	// The time interval between ejection analysis sweeps. This can result in
	// both new ejections as well as hosts being returned to service. Defaults
	// to 10s.
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="interval must be at least 1ms"
	Interval *metav1.Duration `json:"interval,omitempty"`

	// The base time that a host is ejected for. The real time is equal to the
	// base time multiplied by the number of times the host has been ejected.
	// Defaults to 30s.
	// +optional
	// +kubebuilder:default="30s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="baseEjectionTime must be at least 1ms"
	BaseEjectionTime *metav1.Duration `json:"baseEjectionTime,omitempty"`

	// The maximum % of an upstream cluster that can be ejected due to outlier
	// detection. Defaults to 10%.
	// +optional
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	MaxEjectionPercent *int32 `json:"maxEjectionPercent,omitempty"`
}

// +kubebuilder:validation:ExactlyOneOf=header;cookie;sourceIP
type HashPolicy struct {
	// Header specifies a header's value as a component of the hash key.
	// +optional
	Header *Header `json:"header,omitempty"`

	// Cookie specifies a given cookie as a component of the hash key.
	// +optional
	Cookie *Cookie `json:"cookie,omitempty"`

	// SourceIP specifies whether to use the request's source IP address as a component of the hash key.
	// +optional
	SourceIP *SourceIP `json:"sourceIP,omitempty"`

	// Terminal, if set, and a hash key is available after evaluating this policy, will cause Envoy to skip the subsequent policies and
	// use the key as it is.
	// This is useful for defining "fallback" policies and limiting the time Envoy spends generating hash keys.
	// +optional
	Terminal *bool `json:"terminal,omitempty"`
}

type Header struct {
	// Name is the name of the header to use as a component of the hash key.
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`
}

type Cookie struct {
	// Name of the cookie.
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`

	// Path is the name of the path for the cookie.
	// +optional
	Path *string `json:"path,omitempty"`

	// TTL specifies the time to live of the cookie.
	// If specified, a cookie with the TTL will be generated if the cookie is not present.
	// If the TTL is present and zero, the generated cookie will be a session cookie.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	TTL *metav1.Duration `json:"ttl,omitempty"`

	// Secure specifies whether the cookie is secure.
	// If true, the cookie will only be sent over HTTPS.
	// +optional
	Secure *bool `json:"secure,omitempty"`

	// HttpOnly specifies whether the cookie is HTTP only, i.e. not accessible to JavaScript.
	// +optional
	HttpOnly *bool `json:"httpOnly,omitempty"`

	// SameSite controls cross-site sending of cookies.
	// Supported values are Strict, Lax, and None.
	// +optional
	// +kubebuilder:validation:Enum=Strict;Lax;None
	SameSite *string `json:"sameSite,omitempty"`
}

type SourceIP struct{}

// UpstreamProxyProtocol configures the PROXY protocol for upstream connections.
type UpstreamProxyProtocol struct {
	// Version is the PROXY protocol version to use.
	// +optional
	// +kubebuilder:default=V1
	// +kubebuilder:validation:Enum=V1;V2
	Version *ProxyProtocolVersion `json:"version,omitempty"`
}

// ProxyProtocolVersion defines the PROXY protocol version.
// +kubebuilder:validation:Enum=V1;V2
type ProxyProtocolVersion string

const (
	// ProxyProtocolVersionV1 is the human-readable PROXY protocol version 1.
	ProxyProtocolVersionV1 ProxyProtocolVersion = "V1"
	// ProxyProtocolVersionV2 is the binary PROXY protocol version 2.
	ProxyProtocolVersionV2 ProxyProtocolVersion = "V2"
)
