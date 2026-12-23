package kgateway

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
)

// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=listenerpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.kgateway.dev,resources=listenerpolicies/status,verbs=get;update;patch

// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Accepted')].status",description="Listener policy acceptance status"
// +kubebuilder:printcolumn:name="Attached",type=string,JSONPath=".status.ancestors[*].conditions[?(@.type=='Attached')].status",description="Listener policy attachment status"

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={app=kgateway,app.kubernetes.io/name=kgateway}
// +kubebuilder:resource:categories=kgateway
// +kubebuilder:subresource:status
// +kubebuilder:metadata:labels="gateway.networking.k8s.io/policy=Direct"
// ListenerPolicy is used for configuring Envoy listener-level settings that apply to all protocol types (HTTP, HTTPS, TCP, TLS).
// These policies can only target `Gateway` objects.
type ListenerPolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec ListenerPolicySpec `json:"spec"`
	// +optional
	Status gwv1.PolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ListenerPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ListenerPolicy `json:"items"`
}

// ListenerPolicySpec defines the desired state of a listener policy.
type ListenerPolicySpec struct {
	// TargetRefs specifies the target resources by reference to attach the policy to.
	// Only supports `Gateway` resources
	// +optional
	//
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(r, r.kind == 'Gateway' && (!has(r.group) || r.group == 'gateway.networking.k8s.io'))",message="targetRefs may only reference Gateway resource"
	TargetRefs []shared.LocalPolicyTargetReferenceWithSectionName `json:"targetRefs,omitempty"`

	// TargetSelectors specifies the target selectors to select `Gateway` resources to attach the policy to.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.all(r, r.kind == 'Gateway' && (!has(r.group) || r.group == 'gateway.networking.k8s.io'))",message="targetSelectors may only reference Gateway resource"
	TargetSelectors []shared.LocalPolicyTargetSelectorWithSectionName `json:"targetSelectors,omitempty"`

	// Default specifies default listener configuration for all Listeners, unless a per-port
	// configuration is defined.
	// +optional
	Default *ListenerDefaultConfig `json:"default,omitempty"`

	// Per port configuration allows overriding the listener config per port. Once set, this
	// configuration completely replaces the default configuration for all listeners handling traffic
	// that match this port. Unspecified fields in per-port configuration will not inherit values from default.
	//
	// +optional
	// +listType=map
	// +listMapKey=port
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:message="Port for listener configuration must be unique within the Gateway",rule="self.all(t1, self.exists_one(t2, t1.port == t2.port))"
	PerPort []ListenerPortConfig `json:"perPort,omitempty"`
}

type ListenerPortConfig struct {
	// The Port indicates the Port Number to which the Listener configuration will be
	// applied. This configuration will be applied to all Listeners handling
	// traffic that match this port.
	//
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// Listener stores the configuration that will be applied to all Listeners handling
	// matching the given port.
	//
	// +required
	Listener ListenerConfig `json:"listener"`
}

type ListenerConfig struct {
	// ProxyProtocol configures the PROXY protocol listener filter.
	// By default, when set, Envoy will require connections to include the PROXY
	// protocol header. This behavior can be relaxed by setting
	// allowRequestsWithoutProxyProtocol to true, which allows the listener to
	// also accept connections without the PROXY protocol header.
	// This is commonly used when kgateway is behind a load balancer that preserves client IP information.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/listener/proxy_protocol/v3/proxy_protocol.proto
	// +optional
	ProxyProtocol *ProxyProtocolConfig `json:"proxyProtocol,omitempty"`

	// TCPKeepalive configures OS-level TCP keepalive checks for downstream client connections accepted by this listener.
	// +optional
	TCPKeepalive *TCPKeepalive `json:"tcpKeepalive,omitempty"`

	// PerConnectionBufferLimitBytes sets the per-connection buffer limit for all listeners on the gateway.
	// This controls the maximum size of read and write buffers for new connections.
	// When using Envoy as an edge proxy, configuring the listener buffer limit is important to guard against
	// potential attacks or misconfigured downstreams that could hog the proxy's resources.
	// If unspecified, an implementation-defined default is applied (1MiB).
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/listener/v3/listener.proto#envoy-v3-api-field-config-listener-v3-listener-per-connection-buffer-limit-bytes
	// +optional
	// +kubebuilder:validation:Minimum=0
	PerConnectionBufferLimitBytes *int32 `json:"perConnectionBufferLimitBytes,omitempty"`

	// HTTPSettings is intended to be used for configuring the Envoy `HttpConnectionManager` and any other config or policy
	// that should map 1-to-1 with a given HTTP listener, such as the Envoy health check HTTP filter.
	// +optional
	HTTPSettings *HTTPSettings `json:"httpSettings,omitempty"`

	// TCPSettings is intended to be used for configuring the Envoy `TcpProxy` network filter that serves
	// TCP listeners and TLS listeners (both Terminate and Passthrough), such as those backing TCPRoutes and TLSRoutes.
	// +optional
	TCPSettings *TCPSettings `json:"tcpSettings,omitempty"`

	// TransportSocketConnectTimeout is the timeout for the transport socket to complete after a new connection is accepted.
	// If the timeout fires, the connection is closed. Setting this protects Envoy from clients that open connections and
	// then never complete the TLS handshake. Applied to every filter chain on the listener.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/listener/v3/listener_components.proto#envoy-v3-api-field-config-listener-v3-filterchain-transport-socket-connect-timeout
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	TransportSocketConnectTimeout *metav1.Duration `json:"transportSocketConnectTimeout,omitempty"`
}

type ListenerDefaultConfig struct {
	// ClientCertificateValidation configures mutual TLS (mTLS) client certificate validation for the listener.
	// This enables per-listener configuration of CA certificates for client certificate validation,
	// allowing different listeners on the same port to enforce different mTLS trust boundaries.
	// When configured on a ListenerPolicy targeting a specific listener (via sectionName),
	// it overrides any Gateway-level mTLS configuration for that listener.
	// When configured on a ListenerPolicy targeting the whole Gateway (no sectionName), it applies to
	// every TLS-terminating listener of the Gateway, including those of attached ListenerSets, and it
	// overrides the Gateway's spec.tls.frontend validation (default and perPort) for those listeners.
	// A ListenerPolicy targeting a specific listener takes precedence over it, even when that policy's CA
	// certificates cannot be fetched: if it requires client certificates the listener fails, otherwise the
	// Gateway's spec.tls.frontend validation applies to the listener.
	// An invalid ListenerPolicy (its Accepted condition is False) with mode Optional overrides nothing: the
	// validation it would have replaced, from a ListenerPolicy targeting the whole Gateway or from the
	// Gateway's spec.tls.frontend, still applies. With mode Require it is still enforced.
	// CA certificate references without a namespace are resolved in the ListenerPolicy's namespace.
	//
	// Security Note: Per-listener CA certificate validation can be bypassed in scenarios where
	// wildcard listeners (e.g., *.example.com) overlap with more specific hostnames on the same port,
	// due to TLS connection coalescing. For deployments with non-overlapping hostnames per listener,
	// this security concern does not apply. See GEP-91 and GEP-3567 for more details.
	// Reference: https://gateway-api.sigs.k8s.io/geps/gep-91/
	// Reference: https://github.com/kubernetes-sigs/gateway-api/issues/3567
	// +optional
	ClientCertificateValidation *ClientCertificateValidationConfig `json:"clientCertificateValidation,omitempty"`

	ListenerConfig `json:",inline"`
}

// ProxyProtocolConfig configures the PROXY protocol listener filter.
// The presence of this configuration enables PROXY protocol support.
type ProxyProtocolConfig struct {
	// AllowRequestsWithoutProxyProtocol, when true, configures the PROXY protocol
	// listener filter to accept connections that do not include a PROXY protocol
	// header in addition to those that do. This allows a single listener to serve
	// mixed traffic, e.g. PROXY-preserving load balancer traffic plus direct
	// in-cluster traffic on the same port.
	//
	// Security: accepting connections without a PROXY header is non-conformant
	// with the PROXY protocol spec and allows clients to spoof the perceived
	// source address. Only enable this when every source that can reach the
	// listener is trusted. See
	// https://www.haproxy.org/download/2.1/doc/proxy-protocol.txt.
	//
	// Defaults to false.
	//
	// +optional
	AllowRequestsWithoutProxyProtocol *bool `json:"allowRequestsWithoutProxyProtocol,omitempty"`
}

// +kubebuilder:validation:XValidation:message="useRemoteAddress must be set to false if xffTrustedCIDRs is set",rule="!has(self.xffTrustedCIDRs) || (has(self.useRemoteAddress) && !self.useRemoteAddress)"
// +kubebuilder:validation:XValidation:message="only one of xffNumTrustedHops and xffTrustedCIDRs may be set",rule="!has(self.xffNumTrustedHops) || !has(self.xffTrustedCIDRs)"
// +kubebuilder:validation:XValidation:message="forwardClientCertDetails.details requires mode to be AppendForward or SanitizeSet (or unset)",rule="!has(self.forwardClientCertDetails) || !has(self.forwardClientCertDetails.details) || !has(self.forwardClientCertDetails.mode) || self.forwardClientCertDetails.mode == 'AppendForward' || self.forwardClientCertDetails.mode == 'SanitizeSet'"
type HTTPSettings struct {
	// AccessLoggingConfig contains various settings for Envoy's access logging service.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto
	// +kubebuilder:validation:MaxItems=16
	// +optional
	AccessLog []AccessLog `json:"accessLog,omitempty"`

	// Tracing contains various settings for Envoy's tracer.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-tracing
	// +optional
	Tracing *Tracing `json:"tracing,omitempty"`

	// LocalReplies configures how Envoy's local replies are formatted etc.
	// +optional
	LocalReplies *LocalReplyConfig `json:"localReplies,omitempty"`

	// UpgradeConfig contains configuration for HTTP upgrades like WebSocket.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/http/upgrades
	// +optional
	UpgradeConfig *UpgradeConfig `json:"upgradeConfig,omitempty"`

	// UseRemoteAddress determines whether to use the remote address for the original client.
	// Note: If this field is omitted, it will fallback to the default value of 'true', which we set for all Envoy HCMs.
	// Thus, setting this explicitly to true is unnecessary (but will not cause any harm).
	// When true, Envoy will use the remote address of the connection as the client address.
	// When false, Envoy will use the X-Forwarded-For header to determine the client address. Furthermore, SkipXffAppend will implicitly be set to true unless explicitly configured.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-use-remote-address
	// +optional
	UseRemoteAddress *bool `json:"useRemoteAddress,omitempty"`

	// PreserveExternalRequestId determines whether the connection manager will keep the x-request-id header if passed for
	// a request that is edge (Edge request is the request from external clients to front Envoy) and not reset it, which is the current Envoy behaviour. This defaults to false.
	// See here for more information https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-preserve-external-request-id
	// +optional
	PreserveExternalRequestId *bool `json:"preserveExternalRequestId,omitempty"`

	// GenerateRequestId:  Whether the connection manager will generate the x-request-id header if it does not exist.
	// This defaults to true. Generating a random UUID4 is expensive so in high throughput scenarios where this feature is not desired it can be disabled.
	// See here for more information https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-generate-request-id
	// +optional
	GenerateRequestId *bool `json:"generateRequestId,omitempty"`

	// NormalizePath determines whether the connection manager normalizes the path per RFC 3986 before
	// routing, e.g. collapsing `.` and `..` segments and decoding percent-encoded characters. This
	// defaults to true. Disable this if a backend (e.g. an S3-compatible object store) needs to see
	// the original, unnormalized request path.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-normalize-path
	// +optional
	NormalizePath *bool `json:"normalizePath,omitempty"`

	// MergeSlashes determines whether the connection manager merges adjacent slashes in the request
	// path before routing. This defaults to true. Disable this if a backend (e.g. an S3-compatible
	// object store) relies on repeated slashes in the path having meaning, such as object keys that
	// contain "//".
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-merge-slashes
	// +optional
	MergeSlashes *bool `json:"mergeSlashes,omitempty"`

	// PathWithEscapedSlashesAction determines how the connection manager handles requests whose
	// path contains escaped slash sequences (%2F, %2f, %5C, %5c). This runs before path
	// normalization and slash merging. If unset, Envoy's implementation specific default applies,
	// which is currently KeepUnchanged: the escaped sequences are passed through to routing as-is,
	// so a request for /foo%2Fbar does not match a /foo/ prefix.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-path-with-escaped-slashes-action
	// +kubebuilder:validation:Enum=KeepUnchanged;RejectRequest;UnescapeAndRedirect;UnescapeAndForward
	// +optional
	PathWithEscapedSlashesAction *PathWithEscapedSlashesAction `json:"pathWithEscapedSlashesAction,omitempty"`

	// Proxy100Continue determines whether Envoy forwards requests with an
	// Expect: 100-continue header upstream and proxies upstream 100 Continue
	// responses downstream. When unset or false, Envoy handles the response locally.
	// +optional
	Proxy100Continue *bool `json:"proxy100Continue,omitempty"`

	// XffNumTrustedHops is the number of additional ingress proxy hops from the right side of the X-Forwarded-For HTTP header to trust when determining the origin client's IP address.
	// This is mutually exclusive with XffTrustedCIDRs.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-xff-num-trusted-hops
	// +kubebuilder:validation:Minimum=0
	// +optional
	XffNumTrustedHops *int32 `json:"xffNumTrustedHops,omitempty"`

	// XffTrustedCIDRs are ranges of IPs that may appear in the X-Forwarded-For HTTP header and are trusted when determining the origin client's IP address.
	// This is mutually exclusive with XffNumTrustedHops and requires UseRemoteAddress to be set to false.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/http/original_ip_detection/xff/v3/xff.proto#envoy-v3-api-field-extensions-http-original-ip-detection-xff-v3-xffconfig-xff-trusted-cidrs
	// +kubebuilder:validation:MinItems=1
	// +optional
	XffTrustedCIDRs []shared.CIDR `json:"xffTrustedCIDRs,omitempty"`

	// SkipXffAppend specifies whether to skip adding the downstream's remote IP address to the X-Forwarded-For HTTP header.
	// Note: If omitted, this effectively will default to true when UseRemoteAddress is false, such that Envoy acts as a "transparent proxy".
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-skip-xff-append
	// +optional
	SkipXffAppend *bool `json:"skipXFFAppend,omitempty"`

	// ServerHeaderTransformation determines how the server header is transformed.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-server-header-transformation
	// +kubebuilder:validation:Enum=Overwrite;AppendIfAbsent;PassThrough
	// +optional
	ServerHeaderTransformation *ServerHeaderTransformation `json:"serverHeaderTransformation,omitempty"`

	// ServerName determines the value of the server header.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-server-name
	// +optional
	// +kubebuilder:validation:MinLength=1
	ServerName *string `json:"serverName,omitempty"`

	// StreamIdleTimeout is the idle timeout for HTTP streams.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-stream-idle-timeout
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	StreamIdleTimeout *metav1.Duration `json:"streamIdleTimeout,omitempty"`

	// IdleTimeout is the idle timeout for connections.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-msg-config-core-v3-httpprotocoloptions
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

	// MaxRequestsPerConnection sets the maximum number of requests served over a single downstream
	// keepalive connection. When the limit is reached, Envoy closes the connection, which forces
	// clients to reconnect. This allows L4 load balancers like AWS NLB to rebalance long-lived
	// HTTP/2 and gRPC connections across gateway pods.
	// If set to 0 or unspecified, defaults to unlimited.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-field-config-core-v3-httpprotocoloptions-max-requests-per-connection
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxRequestsPerConnection *int32 `json:"maxRequestsPerConnection,omitempty"`

	// MaxHeadersCount sets the maximum number of headers allowed in a request.
	// Downstream requests that exceed this limit will receive a 431 response for HTTP/1.x and a
	// stream reset for HTTP/2. If unset, defaults to Envoy's built-in default of 100.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#envoy-v3-api-field-config-core-v3-httpprotocoloptions-max-headers-count
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxHeadersCount *int32 `json:"maxHeadersCount,omitempty"`

	// Http2ProtocolOptions configures downstream HTTP/2 behavior on the listener's
	// HttpConnectionManager.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#config-core-v3-http2protocoloptions
	// +optional
	Http2ProtocolOptions *ListenerHTTP2ProtocolOptions `json:"http2ProtocolOptions,omitempty"`

	// HealthCheck configures [Envoy health checks](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/http/health_check/v3/health_check.proto)
	// +optional
	HealthCheck *EnvoyHealthCheck `json:"healthCheck,omitempty"`

	// GrpcStats configures Envoy's gRPC statistics filter for per-service/method
	// gRPC metrics (including grpc-status) on this listener.
	// +optional
	GrpcStats *GrpcStats `json:"grpcStats,omitempty"`

	// PreserveHttp1HeaderCase determines whether to preserve the case of HTTP1 request headers.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_conn_man/header_casing
	// +optional
	PreserveHttp1HeaderCase *bool `json:"preserveHttp1HeaderCase,omitempty"`

	// AcceptHTTP10 determines whether to accept incoming HTTP/1.0 and HTTP 0.9 requests.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#config-core-v3-http1protocoloptions
	// +optional
	AcceptHttp10 *bool `json:"acceptHttp10,omitempty"`

	// DefaultHostForHttp10 specifies a default host for HTTP/1.0 requests. This is highly suggested if acceptHttp10 is true and a no-op if acceptHttp10 is false.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/protocol.proto#config-core-v3-http1protocoloptions
	// +optional
	// +kubebuilder:validation:MinLength=1
	DefaultHostForHttp10 *string `json:"defaultHostForHttp10,omitempty"`

	// EarlyRequestHeaderModifier defines header modifications to be applied early in the request processing,
	// before route selection.
	// For example, if you use ExternalAuthz to add a header, you may want to remove it here, to make
	// sure it did not come from the client.
	// +optional
	EarlyRequestHeaderModifier *gwv1.HTTPHeaderFilter `json:"earlyRequestHeaderModifier,omitempty"`

	// ForwardClientCertDetails configures how Envoy handles the x-forwarded-client-cert (XFCC)
	// header and which parts of the downstream client certificate are forwarded to upstream
	// backends. Most modes only have effect on listeners where mTLS is configured. The exceptions
	// are Sanitize, which strips XFCC unconditionally, and AlwaysForwardOnly, which forwards XFCC
	// unconditionally; on a non-mTLS listener under any other mode the setting is a no-op.
	// See: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-forward-client-cert-details
	// +optional
	ForwardClientCertDetails *ForwardClientCertDetails `json:"forwardClientCertDetails,omitempty"`

	// MaxRequestHeadersKb sets the maximum size of request headers that Envoy will accept.
	// If unset, the Envoy default is 60 KiB.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-max-request-headers-kb
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=8192
	MaxRequestHeadersKb *int32 `json:"maxRequestHeadersKb,omitempty"`

	// UuidRequestIdConfig configures the behavior of the UUID request ID extension.
	// This extension sets the x-request-id header to a UUID value.
	// +optional
	UuidRequestIdConfig *UuidRequestIdConfig `json:"uuidRequestIdConfig,omitempty"`

	// StripHostPortMode determines whether, and under what conditions, Envoy will strip the port
	// from the Host/authority header. StripMatchingHostPort strips the port only if it matches
	// the listener's own port. StripAnyHostPort strips the port unconditionally.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-strip-matching-host-port
	// See also: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-strip-any-host-port
	// +kubebuilder:validation:Enum=MatchingPort;AnyPort
	// +optional
	StripHostPortMode *StripHostPortMode `json:"stripHostPortMode,omitempty"`

	// StripTrailingHostDot determines whether Envoy strips the trailing dot from the
	// Host/authority header before any filter processing or route matching. Without this,
	// a request whose host is a fully qualified domain name with a trailing dot (for example
	// "example.com.") does not match routes configured for the hostname "example.com".
	// The stripped value is also what gets forwarded upstream.
	// If unset, the trailing dot is kept (Envoy's default).
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-field-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-strip-trailing-host-dot
	// +optional
	StripTrailingHostDot *bool `json:"stripTrailingHostDot,omitempty"`
}

// TCPSettings configures the Envoy `TcpProxy` network filter.
type TCPSettings struct {
	// AccessLog configures per-connection access logging for the `TcpProxy` filter.
	// It accepts the same configuration as httpSettings.accessLog, except for fields that
	// only apply to HTTP traffic: the statusCodeFilter, headerFilter, grpcStatusFilter and
	// traceableFilter filters, and the additional*ToLog fields of grpcService.
	// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/tcp_proxy/v3/tcp_proxy.proto#envoy-v3-api-field-extensions-filters-network-tcp-proxy-v3-tcpproxy-access-log
	// +kubebuilder:validation:MaxItems=16
	// +optional
	AccessLog []AccessLog `json:"accessLog,omitempty"`
}

// AccessLog represents the top-level access log configuration.
type AccessLog struct {
	// Output access logs to local file
	// +optional
	FileSink *FileSink `json:"fileSink,omitempty"`

	// Send access logs to gRPC service
	// +optional
	GrpcService *AccessLogGrpcService `json:"grpcService,omitempty"`

	// Send access logs to an OTel collector
	// +optional
	OpenTelemetry *OpenTelemetryAccessLogService `json:"openTelemetry,omitempty"`

	// Filter access logs configuration
	// +optional
	Filter *AccessLogFilter `json:"filter,omitempty"`
}

// LocalReplyConfig represents the listener-wide options for local replies returned by Envoy (e.g. errors, direct responses)
// +kubebuilder:validation:AtLeastOneOf=mappers;defaultBodyFormat
type LocalReplyConfig struct {
	// DefaultBodyFormat is the format to use for local reply bodies if it's not overridden by any mapper.
	// You can use the `%LOCAL_REPLY_BODY%` substitution to insert the original reply such as an error message.
	// +optional
	DefaultBodyFormat *shared.BodyFormat `json:"defaultBodyFormat,omitempty"`
	// A list of custom options to apply based on filters. This may override the DefaultBodyFormat.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Mappers []LocalReplyMapper `json:"mappers,omitempty"`
}

// LocalReplyMapper may customize the local reply based on stream, request, and response properties such as status code.
// +kubebuilder:validation:AtLeastOneOf=statusCode;body;bodyFormatOverride;headers
type LocalReplyMapper struct {
	// A filter that determines if this mapper should apply.
	// +required
	Filter AccessLogFilter `json:"filter"`
	// New response status code for the reply if specified. Must be between 200 and 599.
	// +kubebuilder:validation:Minimum=200
	// +kubebuilder:validation:Maximum=599
	// +optional
	StatusCode *uint32 `json:"statusCode,omitempty"`
	// New body text for the reply if specified.
	// Available as `%LOCAL_REPLY_BODY%` in substitution strings.
	// +optional
	Body *string `json:"body,omitempty"`
	// Alternative body format for the reply if specified. Takes precedence over default body format.
	// +optional
	BodyFormatOverride *shared.BodyFormat `json:"bodyFormatOverride,omitempty"`
	// Headers to add or set for the reply if specified.
	// +kubebuilder:validation:XValidation:message="Local reply mappers may only add or modify headers, not remove them",rule="!has(self.remove)"
	// +optional
	Headers *shared.HTTPHeaderFilter `json:"headers,omitempty"`
}

// ListenerHTTP2ProtocolOptions mirrors Http2ProtocolOptions for listener-facing
// policies, but avoids the expensive CEL validations that push the listener CRDs
// over Kubernetes' schema cost budget.
type ListenerHTTP2ProtocolOptions struct {
	// InitialStreamWindowSize is the initial window size for the stream.
	// Valid values range from 65535 (2^16 - 1, HTTP/2 default) to 2147483647 (2^31 - 1, HTTP/2 maximum).
	// Defaults to 16777216 (16 * 1024 * 1024).
	// Values can be specified with units like "64Ki".
	// +optional
	InitialStreamWindowSize *resource.Quantity `json:"initialStreamWindowSize,omitempty"`

	// InitialConnectionWindowSize is similar to InitialStreamWindowSize, but for the connection level.
	// Same range as InitialStreamWindowSize. Defaults to 25165824 (24 * 1024 * 1024).
	// Values can be specified with units like "64Ki".
	// +optional
	InitialConnectionWindowSize *resource.Quantity `json:"initialConnectionWindowSize,omitempty"`

	// The maximum number of concurrent streams that the connection can have.
	// Envoy defaults to 1024.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2147483647
	MaxConcurrentStreams *int32 `json:"maxConcurrentStreams,omitempty"`

	// AllowConnect allows proxying of WebSocket and other upgrades over HTTP/2 by
	// enabling Envoy to handle Extended CONNECT requests (RFC 8441) on the downstream
	// connection. This is required for WebSocket-over-HTTP/2 when the listener advertises
	// h2 in its ALPN; otherwise user agents that use Extended CONNECT (e.g. Firefox) fail
	// to establish WebSocket connections.
	// Defaults to false.
	// +optional
	AllowConnect *bool `json:"allowConnect,omitempty"`
}

// FileSink represents the file sink configuration for access logs.
// +kubebuilder:validation:ExactlyOneOf=stringFormat;jsonFormat
type FileSink struct {
	// the file path to which the file access logging service will sink
	// +required
	Path string `json:"path"`
	// the format string by which envoy will format the log lines
	// https://www.envoyproxy.io/docs/envoy/latest/configuration/observability/access_log/usage#format-strings
	// +optional
	StringFormat *string `json:"stringFormat,omitempty"`
	// the format object by which to envoy will emit the logs in a structured way.
	// https://www.envoyproxy.io/docs/envoy/latest/configuration/observability/access_log/usage#format-dictionaries
	// +optional
	JsonFormat *runtime.RawExtension `json:"jsonFormat,omitempty"`
}

// AccessLogGrpcService represents the gRPC service configuration for access logs.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/access_loggers/grpc/v3/als.proto#envoy-v3-api-msg-extensions-access-loggers-grpc-v3-httpgrpcaccesslogconfig
type AccessLogGrpcService struct {
	CommonAccessLogGrpcService `json:",inline"`

	// Additional request headers to log in the access log
	// +optional
	AdditionalRequestHeadersToLog []string `json:"additionalRequestHeadersToLog,omitempty"`

	// Additional response headers to log in the access log
	// +optional
	AdditionalResponseHeadersToLog []string `json:"additionalResponseHeadersToLog,omitempty"`

	// Additional response trailers to log in the access log
	// +optional
	AdditionalResponseTrailersToLog []string `json:"additionalResponseTrailersToLog,omitempty"`
}

// Common configuration for gRPC access logs.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/access_loggers/grpc/v3/als.proto#envoy-v3-api-msg-extensions-access-loggers-grpc-v3-commongrpcaccesslogconfig
type CommonAccessLogGrpcService struct {
	CommonGrpcService `json:",inline"`

	// name of log stream
	// +required
	LogName string `json:"logName"`
}

// Common gRPC service configuration created by setting `envoy_grpc“ as the gRPC client
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/grpc_service.proto#envoy-v3-api-msg-config-core-v3-grpcservice
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/grpc_service.proto#envoy-v3-api-msg-config-core-v3-grpcservice-envoygrpc
type CommonGrpcService struct {
	// The backend gRPC service. Can be any type of supported backend (Kubernetes Service, kgateway Backend, etc..)
	// +required
	BackendRef gwv1.BackendRef `json:"backendRef"`

	// The :authority header in the grpc request. If this field is not set, the authority header value will be cluster_name.
	// Note that this authority does not override the SNI. The SNI is provided by the transport socket of the cluster.
	// +optional
	Authority *string `json:"authority,omitempty"`

	// Maximum gRPC message size that is allowed to be received. If a message over this limit is received, the gRPC stream is terminated with the RESOURCE_EXHAUSTED error.
	// Defaults to 0, which means unlimited.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxReceiveMessageLength *int32 `json:"maxReceiveMessageLength,omitempty"`

	// This provides gRPC client level control over envoy generated headers. If false, the header will be sent but it can be overridden by per stream option. If true, the header will be removed and can not be overridden by per stream option. Default to false.
	// +optional
	SkipEnvoyHeaders *bool `json:"skipEnvoyHeaders,omitempty"`

	// The timeout for the gRPC request. This is the timeout for a specific request
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// Additional metadata to include in streams initiated to the GrpcService.
	// This can be used for scenarios in which additional ad hoc authorization headers (e.g. x-foo-bar: baz-key) are to be injected
	// +optional
	InitialMetadata []HeaderValue `json:"initialMetadata,omitempty"`

	// Indicates the retry policy for re-establishing the gRPC stream.
	// If max interval is not provided, it will be set to ten times the provided base interval
	// +optional
	RetryPolicy *RetryPolicy `json:"retryPolicy,omitempty"`
}

// Common HTTP service configuration created by setting `http_service` as the OTLP exporter transport.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/http_service.proto
type CommonHttpService struct {
	// The backend HTTP service. Must have a resolvable hostname: a Kubernetes Service, or, for
	// an external endpoint not fronted by a Kubernetes Service (e.g. a SaaS OTLP collector), a
	// kgateway Backend of type Static.
	// To send the request over TLS with custom CA/SAN/mTLS settings, attach a BackendTLSPolicy
	// or BackendConfigPolicy.
	// +required
	BackendRef gwv1.BackendRef `json:"backendRef"`

	// The path to use for the OTLP/HTTP request.
	// Defaults to the standard OTLP path (`/v1/logs` for access logs, `/v1/traces` for tracing).
	// Override this if the collector endpoint is exposed at a different path.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern="^/[-a-zA-Z0-9@:%.+~#?&/=_]+$"
	Path *string `json:"path,omitempty"`

	// The timeout for the HTTP request. Defaults to 2s if not set.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// Additional request headers to add to each request sent to the HTTP service.
	// +optional
	RequestHeadersToAdd []HeaderValue `json:"requestHeadersToAdd,omitempty"`
}

// Common configuration for HTTP access logs.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/http_service.proto
type CommonAccessLogHttpService struct {
	CommonHttpService `json:",inline"`

	// name of log stream
	// +required
	LogName string `json:"logName"`
}

// Header name/value pair.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/base.proto#envoy-v3-api-msg-config-core-v3-headervalue
type HeaderValue struct {
	// Header name.
	// +kubebuilder:validation:MinLength=1
	// +required
	Key string `json:"key"`

	// Header value.
	// +optional
	Value *string `json:"value,omitempty"`
}

// Specifies the retry policy of remote data source when fetching fails.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/base.proto#envoy-v3-api-msg-config-core-v3-retrypolicy
type RetryPolicy struct {
	// Specifies parameters that control retry backoff strategy.
	// the default base interval is 1000 milliseconds and the default maximum interval is 10 times the base interval.
	// +optional
	RetryBackOff *BackoffStrategy `json:"retryBackOff,omitempty"`

	// Specifies the allowed number of retries. Defaults to 1.
	// +optional
	// +kubebuilder:validation:Minimum=1
	NumRetries *int32 `json:"numRetries,omitempty"`
}

// Configuration defining a jittered exponential back off strategy.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/core/v3/backoff.proto#envoy-v3-api-msg-config-core-v3-backoffstrategy
type BackoffStrategy struct {
	// The base interval to be used for the next back off computation. Must be at least 1ms and less than or equal to max_interval.
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1ms')",message="must be at least 1ms"
	BaseInterval metav1.Duration `json:"baseInterval"`

	// Specifies the maximum interval between retries. This parameter is optional, but must be greater than or equal to the base_interval if set. The default is 10 times the base_interval.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	MaxInterval *metav1.Duration `json:"maxInterval,omitempty"`
}

// OpenTelemetryAccessLogService represents the OTel configuration for access logs.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/access_loggers/open_telemetry/v3/logs_service.proto
// +kubebuilder:validation:ExactlyOneOf=grpcService;httpService
type OpenTelemetryAccessLogService struct {
	// Send access logs to gRPC service
	// Mutually exclusive with HttpService.
	// +optional
	GrpcService *CommonAccessLogGrpcService `json:"grpcService,omitempty"`

	// Send access logs to HTTP service
	// Mutually exclusive with GrpcService.
	// +optional
	HttpService *CommonAccessLogHttpService `json:"httpService,omitempty"`

	// OpenTelemetry LogResource fields, following Envoy access logging formatting.
	// +optional
	Body *string `json:"body,omitempty"`

	// If specified, Envoy will not generate built-in resource labels like log_name, zone_name, cluster_name, node_name.
	// +optional
	DisableBuiltinLabels *bool `json:"disableBuiltinLabels,omitempty"`

	// Additional attributes that describe the specific event occurrence.
	// +optional
	Attributes *KeyAnyValueList `json:"attributes,omitempty"`

	// Additional resource attributes that describe the resource.
	// If the `service.name` resource attribute is not specified, it adds it with the default value
	// of the envoy cluster name, ie: `<gateway-name>.<gateway-namespace>`
	// +optional
	ResourceAttributes *KeyAnyValueList `json:"resourceAttributes,omitempty"`
}

// A list of key-value pair that is used to store Span attributes, Link attributes, etc.
type KeyAnyValueList struct {
	// A collection of key/value pairs of key-value pairs.
	// +kubebuilder:validation:items:Type=object
	// +optional
	Values []KeyAnyValue `json:"values,omitempty"`
}

// KeyValue is a key-value pair that is used to store Span attributes, Link attributes, etc.
type KeyAnyValue struct {
	// Attribute keys must be unique
	// +required
	Key string `json:"key"`
	// Value may contain a primitive value such as a string or integer or it may contain an arbitrary nested object containing arrays, key-value lists and primitives.
	// +required
	Value AnyValue `json:"value"`
}

// AnyValue is used to represent any type of attribute value. AnyValue may contain a primitive value such as a string or integer or it may contain an arbitrary nested object containing arrays, key-value lists and primitives.
// This is limited to string and nested values as OTel only supports them
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type AnyValue struct {
	// +optional
	StringValue *string `json:"stringValue,omitempty"`
	// TODO: Add support for ArrayValue && KvListValue
	// +kubebuilder:validation:items:Type=object
	// +kubebuilder:validation:items:XPreserveUnknownFields
	// +optional
	ArrayValue []AnyValue `json:"arrayValue,omitempty"`
	// +kubebuilder:validation:Type=object
	// +kubebuilder:validation:XPreserveUnknownFields
	// +optional
	KvListValue *KeyAnyValueList `json:"kvListValue,omitempty"`
}

// AccessLogFilter represents the top-level filter structure.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-accesslogfilter
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type AccessLogFilter struct {
	*FilterType `json:",inline"` // embedded to allow for validation
	// Performs a logical "and" operation on the result of each individual filter.
	// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-andfilter
	// +kubebuilder:validation:MinItems=2
	// +optional
	AndFilter []FilterType `json:"andFilter,omitempty"`
	// Performs a logical "or" operation on the result of each individual filter.
	// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-orfilter
	// +kubebuilder:validation:MinItems=2
	// +optional
	OrFilter []FilterType `json:"orFilter,omitempty"`
}

// FilterType represents the type of filter to apply (only one of these should be set).
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#envoy-v3-api-msg-config-accesslog-v3-accesslogfilter
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type FilterType struct {
	// +optional
	StatusCodeFilter *StatusCodeFilter `json:"statusCodeFilter,omitempty"`
	// +optional
	DurationFilter *DurationFilter `json:"durationFilter,omitempty"`
	// Filters for requests that are not health check requests.
	// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-nothealthcheckfilter
	// +optional
	NotHealthCheckFilter *bool `json:"notHealthCheckFilter,omitempty"`
	// Filters for requests that are traceable.
	// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-traceablefilter
	// +optional
	TraceableFilter *bool `json:"traceableFilter,omitempty"`
	// +optional
	HeaderFilter *HeaderFilter `json:"headerFilter,omitempty"`
	// +optional
	ResponseFlagFilter *ResponseFlagFilter `json:"responseFlagFilter,omitempty"`
	// +optional
	GrpcStatusFilter *GrpcStatusFilter `json:"grpcStatusFilter,omitempty"`
	// +optional
	CELFilter *CELFilter `json:"celFilter,omitempty"`
	// Filters for random sampling of access logs.
	// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-runtimefilter
	// +optional
	RuntimeFilter *RuntimeFilter `json:"runtimeFilter,omitempty"`
}

// ComparisonFilter represents a filter based on a comparison.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-comparisonfilter
type ComparisonFilter struct {
	// +required
	Op Op `json:"op"`

	// Value to compare against.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=4294967295
	// +kubebuilder:validation:Format=uint32
	// +required
	Value uint32 `json:"value"`
}

// Op represents comparison operators.
// +kubebuilder:validation:Enum=EQ;GE;LE
type Op string

const (
	EQ Op = "EQ" // Equal
	GE Op = "GE" // Greater or equal
	LE Op = "LE" // Less or equal
)

// StatusCodeFilter filters based on HTTP status code.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#envoy-v3-api-msg-config-accesslog-v3-statuscodefilter
type StatusCodeFilter ComparisonFilter

// DurationFilter filters based on request duration.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-durationfilter
type DurationFilter ComparisonFilter

// DenominatorType defines the fraction percentages support several fixed denominator values.
// +kubebuilder:validation:enum=HUNDRED,TEN_THOUSAND,MILLION
type DenominatorType string

const (
	// 100.
	//
	// **Example**: 1/100 = 1%.
	HUNDRED DenominatorType = "HUNDRED"
	// 10,000.
	//
	// **Example**: 1/10000 = 0.01%.
	TEN_THOUSAND DenominatorType = "TEN_THOUSAND"
	// 1,000,000.
	//
	// **Example**: 1/1000000 = 0.0001%.
	MILLION DenominatorType = "MILLION"
)

// HeaderFilter filters requests based on headers.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-headerfilter
type HeaderFilter struct {
	// +required
	Header gwv1.HTTPHeaderMatch `json:"header"`
}

// ResponseFlagFilter filters based on response flags.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-responseflagfilter
type ResponseFlagFilter struct {
	// +kubebuilder:validation:MinItems=1
	// +required
	Flags []string `json:"flags"`
}

// CELFilter filters requests based on Common Expression Language (CEL).
type CELFilter struct {
	// The CEL expressions to evaluate. AccessLogs are only emitted when the CEL expressions evaluates to true.
	// see: https://www.envoyproxy.io/docs/envoy/latest/xds/type/v3/cel.proto#common-expression-language-cel-proto
	// +required
	Match string `json:"match"`
}

// RuntimeFilter filters for random sampling of access logs.
// A request will be logged if the runtime key is set and the request's random value is less than the percent_sampled value.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#config-accesslog-v3-runtimefilter
type RuntimeFilter struct {
	// RuntimeKey identifies the runtime setting used to decide whether to log each request.
	// +required
	// +kubebuilder:validation:MinLength=1
	RuntimeKey string `json:"runtimeKey"`

	// By default, the runtime filter will log on every request when the runtime key is set.
	// If this field is set, it additionally applies a fractional percent check so that only a
	// fraction of requests are logged.
	// +optional
	PercentSampled *FractionalPercent `json:"percentSampled,omitempty"`

	// If set to true, the filter uses Envoy's independent randomness source.
	// When false (the default), the filter uses the runtime key lookup.
	// +optional
	UseIndependentRandomness *bool `json:"useIndependentRandomness,omitempty"`
}

// FractionalPercent represents a fraction as a numerator and denominator.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/v3/percent.proto#envoy-v3-api-msg-type-v3-fractionalpercent
type FractionalPercent struct {
	// Specifies the numerator. Defaults to 0.
	// +required
	// +kubebuilder:validation:Minimum=0
	Numerator int32 `json:"numerator"`

	// Specifies the denominator. If the denominator specified is less than the numerator,
	// the final fractional percentage is capped at 1 (100%).
	// Defaults to HUNDRED.
	// +optional
	// +kubebuilder:validation:Enum=HUNDRED;TEN_THOUSAND;MILLION
	Denominator *DenominatorType `json:"denominator,omitempty"`
}

// GrpcStatusFilter filters gRPC requests based on their response status.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/accesslog/v3/accesslog.proto#enum-config-accesslog-v3-grpcstatusfilter-status
type GrpcStatusFilter struct {
	// +kubebuilder:validation:MinItems=1
	// +optional
	Statuses []GrpcStatus `json:"statuses,omitempty"`
	// +optional
	Exclude *bool `json:"exclude,omitempty"`
}

// Tracing represents the top-level Envoy's tracer.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-tracing
// +kubebuilder:validation:XValidation:message="upstreamOperation requires spawnUpstreamSpan to be true",rule="!has(self.upstreamOperation) || (has(self.spawnUpstreamSpan) && self.spawnUpstreamSpan)"
type Tracing struct {
	// Provider defines the upstream to which envoy sends traces
	// +required
	Provider TracingProvider `json:"provider"`

	// Target percentage of requests managed by this HTTP connection manager that will be force traced if the x-client-trace-id header is set. Defaults to 100%
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	ClientSampling *int32 `json:"clientSampling,omitempty"`

	// Target percentage of requests managed by this HTTP connection manager that will be randomly selected for trace generation, if not requested by the client or not forced. Defaults to 100%
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	RandomSampling *int32 `json:"randomSampling,omitempty"`

	// Target percentage of requests managed by this HTTP connection manager that will be traced after all other sampling checks have been applied (client-directed, force tracing, random sampling). Defaults to 100%
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	OverallSampling *int32 `json:"overallSampling,omitempty"`

	// Whether to annotate spans with additional data. If true, spans will include logs for stream events. Defaults to false
	// +optional
	Verbose *bool `json:"verbose,omitempty"`

	// Maximum length of the request path to extract and include in the HttpUrl tag. Used to truncate lengthy request paths to meet the needs of a tracing backend. Default: 256
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxPathTagLength *int32 `json:"maxPathTagLength,omitempty"`

	// A list of attributes with a unique name to create attributes for the active span.
	// +optional
	Attributes []CustomAttribute `json:"attributes,omitempty"`

	// Create separate tracing span for each upstream request if true. Defaults to false
	// Link to envoy docs for more info
	// +optional
	SpawnUpstreamSpan *bool `json:"spawnUpstreamSpan,omitempty"`

	// Operation is the operation name of the downstream span.
	// It is an Envoy format string, so command operators such as
	// `%REQ(:AUTHORITY)%` may be used; unknown operators are replaced with an empty string.
	// When set, this takes precedence over the route decorator and the
	// `x-envoy-decorator-operation` header.
	// Ref: https://www.envoyproxy.io/docs/envoy/latest/configuration/observability/access_log/usage#command-operators
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	Operation *string `json:"operation,omitempty"`

	// UpstreamOperation is the operation name of the upstream span.
	// It is an Envoy format string, so command operators such as
	// `%REQ(:AUTHORITY)%` may be used; unknown operators are replaced with an empty string.
	// It requires spawnUpstreamSpan to be true (enforced by validation).
	// Ref: https://www.envoyproxy.io/docs/envoy/latest/configuration/observability/access_log/usage#command-operators
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	UpstreamOperation *string `json:"upstreamOperation,omitempty"`
}

// Describes attributes for the active span.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/tracing/v3/custom_tag.proto#envoy-v3-api-msg-type-tracing-v3-customtag
// +kubebuilder:validation:MaxProperties=2
// +kubebuilder:validation:MinProperties=1
type CustomAttribute struct {
	// The name of the attribute
	// +required
	Name string `json:"name"`

	// A literal attribute value.
	// +optional
	Literal *CustomAttributeLiteral `json:"literal,omitempty"`

	// An environment attribute value.
	// +optional
	Environment *CustomAttributeEnvironment `json:"environment,omitempty"`

	// A request header attribute value.
	// +optional
	RequestHeader *CustomAttributeHeader `json:"requestHeader,omitempty"`

	// An attribute to obtain the value from the metadata.
	// +optional
	Metadata *CustomAttributeMetadata `json:"metadata,omitempty"`
}

// Literal type attribute with a static value.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/tracing/v3/custom_tag.proto#type-tracing-v3-customtag-literal
type CustomAttributeLiteral struct {
	// Static literal value to populate the attribute value.
	// +required
	Value string `json:"value"`
}

// Environment type attribute with environment name and default value.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/tracing/v3/custom_tag.proto#type-tracing-v3-customtag-environment
type CustomAttributeEnvironment struct {
	// Environment variable name to obtain the value to populate the attribute value.
	// +required
	Name string `json:"name"`

	// When the environment variable is not found, the attribute value will be populated with this default value if specified,
	// otherwise no attribute will be populated.
	// +optional
	DefaultValue *string `json:"defaultValue,omitempty"`
}

// Header type attribute with header name and default value.
// https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/tracing/v3/custom_tag.proto#type-tracing-v3-customtag-header
type CustomAttributeHeader struct {
	// Header name to obtain the value to populate the attribute value.
	// +required
	Name string `json:"name"`

	// When the header does not exist, the attribute value will be populated with this default value if specified,
	// otherwise no attribute will be populated.
	// +optional
	DefaultValue *string `json:"defaultValue,omitempty"`
}

// Metadata type attribute using MetadataKey to retrieve the protobuf value from Metadata, and populate the attribute value with the canonical JSON representation of it.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/tracing/v3/custom_tag.proto#type-tracing-v3-customtag-metadata
type CustomAttributeMetadata struct {
	// Specify what kind of metadata to obtain attribute value from
	// +required
	Kind MetadataKind `json:"kind"`

	// Metadata key to define the path to retrieve the attribute value.
	// +required
	MetadataKey MetadataKey `json:"metadataKey"`

	// When no valid metadata is found, the attribute value would be populated with this default value if specified, otherwise no attribute would be populated.
	// +optional
	DefaultValue *string `json:"defaultValue,omitempty"`
}

// Describes different types of metadata sources.
// Ref: https://www.envoyproxy.io/docs/envoy/latest/api-v3/type/metadata/v3/metadata.proto#envoy-v3-api-msg-type-metadata-v3-metadatakind-request
// +kubebuilder:validation:Enum=Request;Route;Cluster;Host
type MetadataKind string

const (
	// Request kind of metadata.
	MetadataKindRequest MetadataKind = "Request"
	// Route kind of metadata.
	MetadataKindRoute MetadataKind = "Route"
	// Cluster kind of metadata.
	MetadataKindCluster MetadataKind = "Cluster"
	// Host kind of metadata.
	MetadataKindHost MetadataKind = "Host"
)

// MetadataKey provides a way to retrieve values from Metadata using a key and a path.
type MetadataKey struct {
	// The key name of the Metadata from which to retrieve the Struct
	// +required
	Key string `json:"key"`

	// The path used to retrieve a specific Value from the Struct. This can be either a prefix or a full path,
	// depending on the use case
	// +required
	Path []MetadataPathSegment `json:"path"`
}

// Specifies a segment in a path for retrieving values from Metadata.
type MetadataPathSegment struct {
	// The key used to retrieve the value in the struct
	// +required
	Key string `json:"key"`
}

// TracingProvider defines the list of providers for tracing
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type TracingProvider struct {
	// Tracing contains various settings for Envoy's OTel tracer.
	// +optional
	OpenTelemetry *OpenTelemetryTracingConfig `json:"openTelemetry,omitempty"`

	// Datadog configures Envoy's Datadog tracer, which sends spans to a
	// Datadog Agent (or another collector that accepts the Datadog trace
	// intake API, such as the OpenTelemetry Collector's datadog receiver).
	// +optional
	Datadog *DatadogTracingConfig `json:"datadog,omitempty"`
}

// DatadogTracingConfig represents Envoy's Datadog tracer.
// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/trace/v3/datadog.proto.html
//
// The trace context formats the tracer reads and writes (Datadog, W3C
// tracecontext, B3) are not part of Envoy's tracer config: the Datadog
// tracing library reads them from the DD_TRACE_PROPAGATION_STYLE_EXTRACT and
// DD_TRACE_PROPAGATION_STYLE_INJECT environment variables of the proxy
// container, for example "datadog,tracecontext,b3multi". Set these with the
// env field of the envoy container in GatewayParameters. They apply to every
// listener of the proxy.
type DatadogTracingConfig struct {
	// BackendRef is the collector that receives the traces, typically the
	// trace intake port (8126) of a Datadog Agent. Envoy sends the traces
	// over HTTP/1.1 to the /v0.4/traces path.
	// Can be any type of supported backend (Kubernetes Service, kgateway Backend, etc..)
	// +required
	BackendRef gwv1.BackendRef `json:"backendRef"`

	// ServiceName is the service name reported for the spans Envoy creates.
	// Defaults to the envoy cluster name. Ie: `<gateway-name>.<gateway-namespace>`
	// +optional
	// +kubebuilder:validation:MinLength=1
	ServiceName *string `json:"serviceName,omitempty"`

	// CollectorHostname is the Host header Envoy sends with the traces.
	// Useful for collectors that require a specific hostname.
	// Defaults to the hostname of the backend referenced by backendRef.
	// +optional
	// +kubebuilder:validation:MinLength=1
	CollectorHostname *string `json:"collectorHostname,omitempty"`

	// RemoteConfig enables Datadog Remote Configuration, which lets the
	// tracer be configured from the Datadog UI. Set it to an empty object to
	// enable it with the default polling interval. This can greatly increase
	// the number of connections to the Datadog Agent, since every worker
	// thread of every listener polls for updates.
	// +optional
	RemoteConfig *DatadogRemoteConfig `json:"remoteConfig,omitempty"`
}

// DatadogRemoteConfig configures Datadog Remote Configuration.
type DatadogRemoteConfig struct {
	// PollingInterval is how often the tracer polls for configuration updates.
	// Defaults to the Datadog tracing library's default.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="matches(self, '^([0-9]{1,5}(h|m|s|ms)){1,4}$')",message="invalid duration value"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="pollingInterval must be at least 1s"
	PollingInterval *metav1.Duration `json:"pollingInterval,omitempty"`
}

// OpenTelemetryTracingConfig represents the top-level Envoy's OpenTelemetry tracer.
// See here for more information: https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/trace/v3/opentelemetry.proto.html
// +kubebuilder:validation:ExactlyOneOf=grpcService;httpService
type OpenTelemetryTracingConfig struct {
	// Send traces to the gRPC service
	// Mutually exclusive with HttpService.
	// +optional
	GrpcService *CommonGrpcService `json:"grpcService,omitempty"`

	// Send traces to the HTTP service
	// Mutually exclusive with GrpcService.
	// +optional
	HttpService *CommonHttpService `json:"httpService,omitempty"`

	// The name for the service. This will be populated in the ResourceSpan Resource attributes
	// Defaults to the envoy cluster name. Ie: `<gateway-name>.<gateway-namespace>`
	// +optional
	ServiceName *string `json:"serviceName,omitempty"`

	// An ordered list of resource detectors. Currently supported values are `EnvironmentResourceDetector`
	// +optional
	ResourceDetectors []ResourceDetector `json:"resourceDetectors,omitempty"`

	// Specifies the sampler to be used by the OpenTelemetry tracer. This field can be left empty. In this case, the default Envoy sampling decision is used.
	// Currently supported values are `AlwaysOn`
	// +optional
	Sampler *Sampler `json:"sampler,omitempty"`
}

// ResourceDetector defines the list of supported ResourceDetectors
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type ResourceDetector struct {
	// EnvironmentResourceDetector sets OpenTelemetry resource attributes from the OTEL_RESOURCE_ATTRIBUTES
	// environment variable in the Envoy container.
	// Default enabled if not set. If multiple are set, the last will take precedence.
	// +optional
	EnvironmentResourceDetector *EnvironmentResourceDetectorConfig `json:"environmentResourceDetector,omitempty"`
}

// EnvironmentResourceDetectorConfig specifies the EnvironmentResourceDetector configuration.
type EnvironmentResourceDetectorConfig struct {
	// Enable controls whether the EnvironmentResourceDetector is used.
	// +optional
	// +kubebuilder:default=true
	Enable *bool `json:"enable,omitempty"`
}

// Sampler defines the list of supported Samplers
// +kubebuilder:validation:MaxProperties=1
// +kubebuilder:validation:MinProperties=1
type Sampler struct {
	// +optional
	AlwaysOn *AlwaysOnConfig `json:"alwaysOnConfig,omitempty"`
}

// AlwaysOnConfig specified the AlwaysOn samplerc
type AlwaysOnConfig struct{}

// GrpcStatus represents possible gRPC statuses.
// +kubebuilder:validation:Enum=OK;CANCELED;UNKNOWN;INVALID_ARGUMENT;DEADLINE_EXCEEDED;NOT_FOUND;ALREADY_EXISTS;PERMISSION_DENIED;RESOURCE_EXHAUSTED;FAILED_PRECONDITION;ABORTED;OUT_OF_RANGE;UNIMPLEMENTED;INTERNAL;UNAVAILABLE;DATA_LOSS;UNAUTHENTICATED
type GrpcStatus string

const (
	OK                  GrpcStatus = "OK"
	CANCELED            GrpcStatus = "CANCELED"
	UNKNOWN             GrpcStatus = "UNKNOWN"
	INVALID_ARGUMENT    GrpcStatus = "INVALID_ARGUMENT"
	DEADLINE_EXCEEDED   GrpcStatus = "DEADLINE_EXCEEDED"
	NOT_FOUND           GrpcStatus = "NOT_FOUND"
	ALREADY_EXISTS      GrpcStatus = "ALREADY_EXISTS"
	PERMISSION_DENIED   GrpcStatus = "PERMISSION_DENIED"
	RESOURCE_EXHAUSTED  GrpcStatus = "RESOURCE_EXHAUSTED"
	FAILED_PRECONDITION GrpcStatus = "FAILED_PRECONDITION"
	ABORTED             GrpcStatus = "ABORTED"
	OUT_OF_RANGE        GrpcStatus = "OUT_OF_RANGE"
	UNIMPLEMENTED       GrpcStatus = "UNIMPLEMENTED"
	INTERNAL            GrpcStatus = "INTERNAL"
	UNAVAILABLE         GrpcStatus = "UNAVAILABLE"
	DATA_LOSS           GrpcStatus = "DATA_LOSS"
	UNAUTHENTICATED     GrpcStatus = "UNAUTHENTICATED"
)

// UpgradeConfig represents configuration for HTTP upgrades.
type UpgradeConfig struct {
	// EnabledUpgrades lists the HTTP upgrade types to enable, such as "websocket"
	// and "CONNECT". Enabling "CONNECT" allows CONNECT requests to be proxied
	// upstream without termination. To terminate CONNECT and forward its payload
	// as raw TCP data, configure httpUpgrade in a TrafficPolicy.
	// +kubebuilder:validation:MinItems=1
	// +optional
	EnabledUpgrades []string `json:"enabledUpgrades,omitempty"`
}

// ServerHeaderTransformation determines how the server header is transformed.
type ServerHeaderTransformation string

const (
	// OverwriteServerHeaderTransformation overwrites the server header.
	OverwriteServerHeaderTransformation ServerHeaderTransformation = "Overwrite"
	// AppendIfAbsentServerHeaderTransformation appends to the server header if it's not present.
	AppendIfAbsentServerHeaderTransformation ServerHeaderTransformation = "AppendIfAbsent"
	// PassThroughServerHeaderTransformation passes through the server header unchanged.
	PassThroughServerHeaderTransformation ServerHeaderTransformation = "PassThrough"
)

// StripHostPortMode determines whether or not Envoy strips the port component from the
// Host/authority header.
type StripHostPortMode string

const (
	// StripMatchingHostPortMode strips the port from the header if and only if it matches
	// the listener's own port.
	StripMatchingHostPortMode StripHostPortMode = "MatchingPort"
	// StripAnyHostPortMode strips any port from the header, regardless of its value.
	StripAnyHostPortMode StripHostPortMode = "AnyPort"
)

// PathWithEscapedSlashesAction determines how Envoy handles escaped slash sequences
// (%2F, %2f, %5C, %5c) in the request path.
type PathWithEscapedSlashesAction string

const (
	// PathWithEscapedSlashesActionKeepUnchanged keeps the escaped sequences as-is.
	PathWithEscapedSlashesActionKeepUnchanged PathWithEscapedSlashesAction = "KeepUnchanged"
	// PathWithEscapedSlashesActionRejectRequest rejects the request with a 400 status.
	PathWithEscapedSlashesActionRejectRequest PathWithEscapedSlashesAction = "RejectRequest"
	// PathWithEscapedSlashesActionUnescapeAndRedirect unescapes the sequences and redirects the
	// client to the resulting path.
	PathWithEscapedSlashesActionUnescapeAndRedirect PathWithEscapedSlashesAction = "UnescapeAndRedirect"
	// PathWithEscapedSlashesActionUnescapeAndForward unescapes the sequences and forwards the
	// request with the resulting path.
	PathWithEscapedSlashesActionUnescapeAndForward PathWithEscapedSlashesAction = "UnescapeAndForward"
)

// EnvoyHealthCheck represents configuration for Envoy's health check filter.
// The filter will be configured in No pass through mode, and will only match requests with the specified path.
type EnvoyHealthCheck struct {
	// Path defines the exact path that will be matched for health check requests.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern="^/[-a-zA-Z0-9@:%.+~#?&/=_]+$"
	// +required
	Path string `json:"path"`
}

// GrpcStats configures Envoy's gRPC statistics HTTP filter
// (envoy.filters.http.grpc_stats), emitting per-service/method gRPC metrics
// that upstream_rq_xx cannot express (gRPC is HTTP 200 regardless of grpc-status).
//
// Exactly one of statsForAllMethods or methodAllowlist must be set.
//
// +kubebuilder:validation:XValidation:message="exactly one of statsForAllMethods or methodAllowlist must be set",rule="has(self.statsForAllMethods) != has(self.methodAllowlist)"
type GrpcStats struct {
	// StatsForAllMethods enables emitting stats for every gRPC method seen on the
	// listener. Mutually exclusive with methodAllowlist.
	//
	// Every distinct method name that a client sends creates a new set of stats,
	// and Envoy never frees them, so clients can grow proxy memory and the
	// /metrics output without bound by sending made-up method names. Envoy
	// documents this option as safe only when all clients are trusted. For a
	// listener that untrusted clients can reach, use methodAllowlist instead.
	// Only requests that a route sends to a backend are counted, so a listener
	// whose GRPCRoutes match only exact service and method pairs creates stats
	// for those names alone.
	// +optional
	StatsForAllMethods *bool `json:"statsForAllMethods,omitempty"`

	// MethodAllowlist entries are fully-qualified gRPC methods, e.g. "/pkg.Service/Method".
	// Only methods in this list get per-method stats. Mutually exclusive with statsForAllMethods.
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=128
	MethodAllowlist []string `json:"methodAllowlist,omitempty"`

	// EnableUpstreamStats emits a histogram for the upstream (wire) latency of each request.
	// +optional
	EnableUpstreamStats *bool `json:"enableUpstreamStats,omitempty"`
}

// UuidRequestIdConfig configures the UUID request ID extension.
// Based on: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/request_id/uuid/v3/uuid.proto
type UuidRequestIdConfig struct {
	// PackTraceReason determines if the trace sampling decision is embedded into the UUID.
	// Defaults to true. Set to false to prevent Envoy from mutating the Request ID,
	// which is useful when preserving exact UUIDs from external systems.
	// +optional
	PackTraceReason *bool `json:"packTraceReason,omitempty"`

	// UseRequestIDForTraceSampling determines if the Request ID is used to calculate the
	// trace sampling decision. Defaults to true. This ensures consistent sampling decisions
	// for a given Request ID across the mesh.
	// +optional
	UseRequestIDForTraceSampling *bool `json:"useRequestIdForTraceSampling,omitempty"`
}

// ClientCertificateValidationConfig configures mutual TLS (mTLS) client certificate validation.
type ClientCertificateValidationConfig struct {
	// Mode specifies how the listener should enforce client certificate validation.
	// +kubebuilder:validation:Enum=Require;Optional
	// +required
	Mode ClientCertificateValidationMode `json:"mode"`

	// CACertificateRefs contains references to Kubernetes Secrets or ConfigMaps containing
	// CA certificates. Multiple references will be combined into a single trusted CA pool for the listener.
	// The referenced Secrets/ConfigMaps must have a ca.crt key containing the PEM data.
	// A reference without a namespace is resolved in the ListenerPolicy's namespace. A reference to another
	// namespace requires a ReferenceGrant in that namespace that allows references from ListenerPolicy.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	// +required
	CACertificateRefs []gwv1.ObjectReference `json:"caCertificateRefs"`
}

// ClientCertificateValidationMode specifies how client certificate validation is enforced.
type ClientCertificateValidationMode string

const (
	// ClientCertificateValidationModeRequire requires the client to present a valid certificate.
	// The connection will be rejected if no valid client certificate is presented.
	ClientCertificateValidationModeRequire ClientCertificateValidationMode = "Require"

	// ClientCertificateValidationModeOptional allows connections without client certificates
	// but validates the certificate if one is presented. If validation fails, the connection is rejected.
	ClientCertificateValidationModeOptional ClientCertificateValidationMode = "Optional"
)

// ForwardClientCertDetails configures how Envoy handles the x-forwarded-client-cert (XFCC)
// header forwarded to upstream backends.
type ForwardClientCertDetails struct {
	// Mode controls how Envoy handles the XFCC header on the request forwarded upstream.
	// If unset and Details is provided, Mode defaults to SanitizeSet.
	// If both Mode and Details are unset, this field has no effect.
	//
	// - Sanitize: do not send the XFCC header upstream.
	// - ForwardOnly: forward the XFCC header in the request unchanged.
	// - AppendForward: append the current client's details to the XFCC header.
	// - SanitizeSet: reset the XFCC header with the current client's details, ignoring any client-supplied value.
	// - AlwaysForwardOnly: always forward the XFCC header, even for non-mTLS connections.
	//
	// +kubebuilder:validation:Enum=Sanitize;ForwardOnly;AppendForward;SanitizeSet;AlwaysForwardOnly
	// +optional
	Mode *ForwardClientCertMode `json:"mode,omitempty"`

	// Details selects which fields from the downstream client certificate are written into
	// the XFCC header that is sent upstream. These fields are only honored by Envoy when
	// Mode is AppendForward or SanitizeSet.
	// +optional
	Details *SetCurrentClientCertDetails `json:"details,omitempty"`
}

// ForwardClientCertMode is the XFCC header forwarding mode for HTTP Connection Manager.
type ForwardClientCertMode string

const (
	// ForwardClientCertModeSanitize strips the XFCC header from requests forwarded upstream.
	ForwardClientCertModeSanitize ForwardClientCertMode = "Sanitize"
	// ForwardClientCertModeForwardOnly forwards the XFCC header from the request unchanged.
	ForwardClientCertModeForwardOnly ForwardClientCertMode = "ForwardOnly"
	// ForwardClientCertModeAppendForward appends the current client's details to the XFCC header.
	ForwardClientCertModeAppendForward ForwardClientCertMode = "AppendForward"
	// ForwardClientCertModeSanitizeSet resets the XFCC header with the current client's details,
	// ignoring any client-supplied value.
	ForwardClientCertModeSanitizeSet ForwardClientCertMode = "SanitizeSet"
	// ForwardClientCertModeAlwaysForwardOnly always forwards the XFCC header, even for non-mTLS connections.
	ForwardClientCertModeAlwaysForwardOnly ForwardClientCertMode = "AlwaysForwardOnly"
)

// SetCurrentClientCertDetails selects fields from the downstream client certificate to include
// in the XFCC header when Envoy sets or appends it. Fields default to false when unset.
// See: https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/network/http_connection_manager/v3/http_connection_manager.proto#envoy-v3-api-msg-extensions-filters-network-http-connection-manager-v3-httpconnectionmanager-setcurrentclientcertdetails
type SetCurrentClientCertDetails struct {
	// Subject forwards the certificate Subject in the XFCC header.
	// +optional
	Subject *bool `json:"subject,omitempty"`

	// Cert forwards the entire client certificate in URL-encoded PEM format in the XFCC header.
	// +optional
	Cert *bool `json:"cert,omitempty"`

	// Chain forwards the entire client certificate chain (including the leaf certificate) in
	// URL-encoded PEM format in the XFCC header.
	// +optional
	Chain *bool `json:"chain,omitempty"`

	// DNS forwards DNS-type Subject Alternative Names from the client certificate in the XFCC header.
	// +optional
	DNS *bool `json:"dns,omitempty"`

	// URI forwards the URI-type Subject Alternative Name from the client certificate in the XFCC header.
	// +optional
	URI *bool `json:"uri,omitempty"`
}
