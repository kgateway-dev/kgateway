package ir

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/slices"
	"istio.io/istio/pkg/util/smallset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

type ObjectSource struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// GetKind returns the kind of the route.
func (c ObjectSource) GetGroupKind() schema.GroupKind {
	return schema.GroupKind{
		Group: c.Group,
		Kind:  c.Kind,
	}
}

// GetName returns the name of the route.
func (c ObjectSource) GetName() string {
	return c.Name
}

// GetNamespace returns the namespace of the route.
func (c ObjectSource) GetNamespace() string {
	return c.Namespace
}

func (c ObjectSource) ResourceName() string {
	return buildObjectSourceName(c.Group, c.Kind, c.Namespace, c.Name)
}

func (c ObjectSource) String() string {
	return buildObjectSourceName(c.Group, c.Kind, c.Namespace, c.Name)
}

// buildObjectSourceName produces "group/kind/namespace/name" without the
// fmt.Sprintf format-parse overhead. Hot path for KRT keying.
func buildObjectSourceName(group, kind, namespace, name string) string {
	var sb strings.Builder
	sb.Grow(len(group) + len(kind) + len(namespace) + len(name) + 3)
	sb.WriteString(group)
	sb.WriteByte('/')
	sb.WriteString(kind)
	sb.WriteByte('/')
	sb.WriteString(namespace)
	sb.WriteByte('/')
	sb.WriteString(name)
	return sb.String()
}

func (c ObjectSource) Equals(in ObjectSource) bool {
	return c.Namespace == in.Namespace && c.Name == in.Name && c.Group == in.Group && c.Kind == in.Kind
}

func (c ObjectSource) NamespacedName() types.NamespacedName {
	return types.NamespacedName{
		Namespace: c.Namespace,
		Name:      c.Name,
	}
}

type Namespaced interface {
	GetName() string
	GetNamespace() string
}

type AppProtocol string

const (
	DefaultAppProtocol AppProtocol = ""
	// HTTP1AppProtocol is an explicit HTTP/1.1 app protocol. It is handled like DefaultAppProtocol,
	// except that a backend with a BackendTLSPolicy keeps HTTP/1.1 instead of negotiating it via ALPN.
	HTTP1AppProtocol     AppProtocol = "http1"
	HTTP2AppProtocol     AppProtocol = "http2"
	WebSocketAppProtocol AppProtocol = "ws"
)

// HTTPAppProtocolName is the IANA and istio app protocol for HTTP/1.1.
const HTTPAppProtocolName = "http"

// kubernetesWssAppProtocol is the GEP-1911 app protocol for WebSocket over TLS.
// It is only valid on Services; TLS comes from a BackendTLSPolicy.
const kubernetesWssAppProtocol = "kubernetes.io/wss"

// ParseAppProtocol takes an app protocol string provided on a Backend or Kubernetes Service, and maps it
// to one of the app protocol types supported by kgateway (http1, http2, websocket, or default).
// Recognizes http2 app protocols defined by istio (https://istio.io/latest/docs/ops/configuration/traffic-management/protocol-selection/)
// and GEP-1911 (https://gateway-api.sigs.k8s.io/geps/gep-1911/#api-semantics).
func ParseAppProtocol(appProtocol *string) AppProtocol {
	switch strings.ToLower(ptr.Deref(appProtocol, "")) {
	case string(kgateway.AppProtocolHttp2):
		fallthrough
	case string(kgateway.AppProtocolGrpc):
		fallthrough
	case string(kgateway.AppProtocolGrpcWeb):
		fallthrough
	case string(kgateway.AppProtocolKubernetesH2C):
		return HTTP2AppProtocol
	case HTTPAppProtocolName:
		return HTTP1AppProtocol
	case string(kgateway.AppProtocolKubernetesWs):
		fallthrough
	case kubernetesWssAppProtocol:
		return WebSocketAppProtocol
	default:
		return DefaultAppProtocol
	}
}

// BackendObjectIR is the IR representation of a single backend target.
//
// Construct instances with NewBackendObjectIR and use the accessor methods
// below for cluster-name-relevant identity fields. Those inputs are kept
// private so callers cannot accidentally mutate cached derived values such as
// ResourceName() and ClusterName() after construction.
type BackendObjectIR struct {
	// objectSource identifies the source resource. Keep it private so callers
	// cannot mutate cluster-name-relevant fields after construction.
	objectSource ObjectSource
	// optional port for if ObjectSource is a service that can have multiple ports.
	// Encoded into resourceName and clusterName, so equality is covered by those comparisons.
	// +noKrtEquals
	port int32
	// optional port name for the backend (e.g., "https", "http"). Used for sectionName based
	// policy attachment (e.g., BackendTLSPolicy targeting a specific port by name).
	PortName string
	// optional application protocol for the backend. Can be used to enable http2.
	AppProtocol AppProtocol

	// prefix the cluster name with this string to distinguish it from other GVKs.
	// kept private and immutable after construction. each (group, kind) pair
	// should have a unique prefix because it shows up in stats.
	// +noKrtEquals gvPrefix is compared in ClusterName()
	gvPrefix string
	// for things that integrate with destination rule, we need to know what hostname to use.
	CanonicalHostname string
	// original object. Opaque to us other than metadata.
	Obj metav1.Object

	// can this just be any?
	// i think so, assuming obj -> objir is a 1:1 mapping.
	ObjIr interface{ Equals(any) bool }

	// Aliases that we can key by when referencing this backend from policy or routes.
	Aliases []ObjectSource

	// ExtraKey allows ensuring uniqueness in the KRT key
	// when there is more than one backend per ObjectSource+port.
	// TODO this is a hack for ServiceEntry to workaround only having one
	// CanonicalHostname. We should see if it's possible to have multiple
	// CanonicalHostnames.
	// Encoded into resourceName and clusterName, so equality is covered by those comparisons.
	// +noKrtEquals
	extraKey string

	// RequiresPolicyStatus indicates if this Backend may require updating status of an attached policy.
	// This is a precomputation derived from AttachedPolicies, which is already compared in Equals.
	// +noKrtEquals
	RequiresPolicyStatus bool

	AttachedPolicies AttachedPolicies

	// Errors is a list of errors, if any, encountered while constructing this BackendObject
	// Not added to Equals() as it is derived from the inner ObjIr, which is already evaluated
	// +noKrtEquals
	Errors []error

	// resourceName is the pre-calculated resource name. used as the krt resource name.
	resourceName string

	// clusterName is the pre-calculated Envoy cluster name.
	// +noKrtEquals We compare the cached ClusterName in Equals()
	clusterName string

	// TrafficDistribution is the desired traffic distribution for the backend.
	TrafficDistribution wellknown.TrafficDistribution

	// DisableIstioAutoMTLS indicates if Istio auto-mTLS should be disabled for this backend
	DisableIstioAutoMTLS bool

	// GatewayBackendClientCertificate contains a Gateway-scoped backend client certificate.
	// When set, the backend must be translated to a distinct cluster so the client
	// identity does not leak across Gateways that share the same backend.
	GatewayBackendClientCertificate *GatewayBackendClientCertificateIR

	// SupportedRouteKinds lists the route kinds that may reference this backend
	// through a backendRef. Nil means every route kind.
	//
	// A backend plugin sets this when the backend only works on a particular data
	// path. A backend that depends on an HTTP filter has nothing to
	// attach to on a TCPRoute or TLSRoute. Declaring the supported kinds here lets
	// the route translator reject the reference with ResolvedRefs=False/InvalidKind
	// instead.
	SupportedRouteKinds []schema.GroupKind
}

// HTTPRouteKinds is the set of route kinds that carry HTTP traffic. A backend plugin
// whose backend is realised through HTTP filters sets SupportedRouteKinds to this.
var HTTPRouteKinds = []schema.GroupKind{
	wellknown.HTTPRouteGVK.GroupKind(),
	wellknown.GRPCRouteGVK.GroupKind(),
}

// SupportsRouteKind reports whether a route of the given kind may reference this
// backend. A backend that declares no SupportedRouteKinds supports every kind.
func (c BackendObjectIR) SupportsRouteKind(gk schema.GroupKind) bool {
	if len(c.SupportedRouteKinds) == 0 {
		return true
	}
	return slices.Contains(c.SupportedRouteKinds, gk)
}

// NewBackendObjectIR creates a BackendObjectIR with pre-calculated resource and
// cluster names. Callers should pass the final cluster prefix up front; if
// empty, the lower-cased backend kind is used and stored on the IR.
func NewBackendObjectIR(objSource ObjectSource, port int32, extraKey, gvPrefix string) BackendObjectIR {
	if gvPrefix == "" {
		gvPrefix = strings.ToLower(objSource.Kind)
	}

	return BackendObjectIR{
		objectSource: objSource,
		port:         port,
		gvPrefix:     gvPrefix,
		extraKey:     extraKey,
		resourceName: BackendResourceName(objSource, port, extraKey),
		clusterName:  buildClusterName(gvPrefix, objSource.Kind, objSource.Namespace, objSource.Name, extraKey, port),
	}
}

func BackendResourceName(objSource ObjectSource, port int32, extraKey string) string {
	var sb strings.Builder
	sb.WriteString(objSource.ResourceName())
	fmt.Fprintf(&sb, ":%d", port)

	if extraKey != "" {
		sb.WriteRune('_')
		sb.WriteString(extraKey)
	}
	return sb.String()
}

// ResourceName returns the pre-calculated resource name for this backend.
// This method is required to implement the krt.Named interface.
func (c BackendObjectIR) ResourceName() string {
	return c.resourceName
}

// Equals has a pointer receiver so that krt finds it for both
// krt.Collection[BackendObjectIR] and krt.Collection[*BackendObjectIR]. With a
// value receiver, a pointer collection has no Equaler[*BackendObjectIR] and krt
// falls back to reflect.DeepEqual, which walks attached policy IR protos and
// races with goroutines that marshal clusters built from them.
func (c *BackendObjectIR) Equals(in *BackendObjectIR) bool {
	if !c.objectSource.Equals(in.objectSource) {
		return false
	}
	if c.resourceName != in.resourceName {
		return false
	}
	if c.PortName != in.PortName {
		return false
	}
	if c.AppProtocol != in.AppProtocol {
		return false
	}
	if c.CanonicalHostname != in.CanonicalHostname {
		return false
	}
	if !slices.EqualFunc(c.Aliases, in.Aliases, ObjectSource.Equals) {
		return false
	}
	if !versionEquals(c.Obj, in.Obj) {
		return false
	}
	// Compare ObjIr symmetrically so adding or removing plugin state always
	// invalidates the row, regardless of which object is the receiver.
	if (c.ObjIr == nil) != (in.ObjIr == nil) {
		return false
	}
	if c.ObjIr != nil && !c.ObjIr.Equals(in.ObjIr) {
		return false
	}
	if !c.AttachedPolicies.Equals(in.AttachedPolicies) {
		return false
	}
	if c.ClusterName() != in.ClusterName() {
		return false
	}
	if c.DisableIstioAutoMTLS != in.DisableIstioAutoMTLS {
		return false
	}
	if c.TrafficDistribution != in.TrafficDistribution {
		return false
	}
	if !equalsGatewayBackendClientCertificate(c.GatewayBackendClientCertificate, in.GatewayBackendClientCertificate) {
		return false
	}
	if !slices.Equal(c.SupportedRouteKinds, in.SupportedRouteKinds) {
		return false
	}
	return true
}

func (c BackendObjectIR) CloneForGatewayBackendClientCertificate(
	gateway ObjectSource,
	clientCertificate *GatewayBackendClientCertificateIR,
) BackendObjectIR {
	clone := c
	clone.extraKey = gatewayBackendClientCertificateExtraKey(c.extraKey, gateway)
	clone.resourceName = BackendResourceName(clone.objectSource, clone.port, clone.extraKey)
	clone.clusterName = buildClusterName(clone.gvPrefix, clone.objectSource.Kind, clone.objectSource.Namespace, clone.objectSource.Name, clone.extraKey, clone.port)
	clone.GatewayBackendClientCertificate = clientCertificate
	return clone
}

func gatewayBackendClientCertificateExtraKey(baseExtraKey string, gateway ObjectSource) string {
	suffix := fmt.Sprintf("gw_backend_client_cert_%s_%s", gateway.Namespace, gateway.Name)
	if baseExtraKey == "" {
		return suffix
	}
	return baseExtraKey + "_" + suffix
}

func (c BackendObjectIR) ClusterName() string {
	return c.clusterName
}

func buildClusterName(gvPrefix, kind, namespace, name, extraKey string, port int32) string {
	// TODO: fix this to somthing that's friendly to stats
	if gvPrefix == "" {
		gvPrefix = strings.ToLower(kind)
	}
	// Use strings.Builder + strconv to avoid fmt.Sprintf overhead since this
	// runs on a hot translation path. Capacity: fields + up to 4 underscores +
	// up to 5-digit port.
	var sb strings.Builder
	sb.Grow(len(gvPrefix) + len(namespace) + len(name) + len(extraKey) + 9)
	sb.WriteString(gvPrefix)
	sb.WriteByte('_')
	sb.WriteString(namespace)
	sb.WriteByte('_')
	sb.WriteString(name)
	if extraKey != "" {
		sb.WriteByte('_')
		sb.WriteString(extraKey)
	}
	sb.WriteByte('_')
	sb.WriteString(strconv.Itoa(int(port)))
	return sb.String()
}

// GetObjectSource returns the immutable identity for this backend.
func (c BackendObjectIR) GetObjectSource() ObjectSource {
	return c.objectSource
}

// GetGroupKind returns the backend source GroupKind.
func (c BackendObjectIR) GetGroupKind() schema.GroupKind {
	return c.objectSource.GetGroupKind()
}

// GetName returns the backend source name.
func (c BackendObjectIR) GetName() string {
	return c.objectSource.GetName()
}

// GetNamespace returns the backend source namespace.
func (c BackendObjectIR) GetNamespace() string {
	return c.objectSource.GetNamespace()
}

// NamespacedName returns the backend source namespaced name.
func (c BackendObjectIR) NamespacedName() types.NamespacedName {
	return c.objectSource.NamespacedName()
}

// GetPort returns the backend port associated with this backend instance.
func (c BackendObjectIR) GetPort() int32 {
	return c.port
}

func (c BackendObjectIR) GetObjectLabels() map[string]string {
	if c.Obj == nil {
		return make(map[string]string)
	}
	return c.Obj.GetLabels()
}

func (c BackendObjectIR) GetAttachedPolicies() AttachedPolicies {
	return c.AttachedPolicies
}

// BackendObjectStatus carries additional status conditions that a backend plugin
// contributes to a Backend resource beyond the Accepted condition (e.g. the EC2
// EndpointsDiscovered condition produced by runtime endpoint discovery). Each entry
// is keyed by the Backend it applies to via Source. LastTransitionTime and
// ObservedGeneration are intentionally left unset here; they are assigned when the
// final Backend status is built.
type BackendObjectStatus struct {
	// Source identifies the Backend these conditions apply to.
	Source ObjectSource
	// Conditions is the set of status conditions to merge onto the Backend.
	Conditions []metav1.Condition
}

func (c BackendObjectStatus) ResourceName() string {
	return c.Source.ResourceName()
}

func (c BackendObjectStatus) Equals(in BackendObjectStatus) bool {
	if !c.Source.Equals(in.Source) {
		return false
	}
	if len(c.Conditions) != len(in.Conditions) {
		return false
	}
	// Compare by condition type rather than by position: conditions form a set keyed by
	// Type, so a reordering of otherwise-identical conditions must not register as a
	// change (which would trigger spurious recomputation and redundant status writes).
	other := make(map[string]metav1.Condition, len(in.Conditions))
	for _, cond := range in.Conditions {
		other[cond.Type] = cond
	}
	for _, a := range c.Conditions {
		b, ok := other[a.Type]
		if !ok || a.Status != b.Status || a.Reason != b.Reason || a.Message != b.Message {
			return false
		}
	}
	return true
}

type Secret struct {
	// Ref to source object. sometimes the group and kind are not populated from api-server, so
	// set them explicitly here, and pass this around as the reference.
	// TODO: why does this have json tag?
	ObjectSource

	// original object. Opaque to us other than metadata.
	Obj metav1.Object

	// Data is compared directly. versionEquals(Obj) only reads resourceVersion when generation
	// is zero, and a Secret created with metadata.generation set keeps that generation across
	// data updates, so the version alone can miss a rotation.
	Data map[string][]byte

	// TLSValidation keeps the result of ValidateTLS, so the listeners that reference this
	// Secret validate it once instead of once each. Copies of a Secret share it. The Secret
	// collection builds a new Secret for each version of the object, so a changed Secret is
	// validated again. When nil, ValidateTLS checks on every call.
	// +noKrtEquals derived from Data
	TLSValidation *SecretValidation
}

func (c Secret) ResourceName() string {
	return c.ObjectSource.ResourceName()
}

func (c Secret) Equals(in Secret) bool {
	return c.ObjectSource.Equals(in.ObjectSource) &&
		versionEquals(c.Obj, in.Obj) &&
		maps.EqualFunc(c.Data, in.Data, bytes.Equal)
}

var (
	_ krt.ResourceNamer   = Secret{}
	_ krt.Equaler[Secret] = Secret{}
	_ json.Marshaler      = Secret{}
)

func (l Secret) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name      string
		Namespace string
		Kind      string
		Data      string
	}{
		Name:      l.Name,
		Namespace: l.Namespace,
		Kind:      fmt.Sprintf("%T", l.Obj),
		Data:      "[REDACTED]",
	})
}

// TODO: why is this in backend.go?
type Listener struct {
	gwv1.Listener
	Parent client.Object
	// ParentGVK is the kind Parent was read as. Read the parent's kind from here and never from
	// Parent's TypeMeta: typed informers leave TypeMeta empty, and one Go type can back several
	// kinds (a legacy XListenerSet is normalized into a *gwv1.ListenerSet). Whoever builds the
	// Listener sets it.
	ParentGVK         schema.GroupVersionKind
	AttachedPolicies  AttachedPolicies
	PolicyAncestorRef gwv1.ParentReference
}

func (listener Listener) GetParentReporter(reporter reporter.Reporter) reporter.GatewayReporter {
	switch t := listener.Parent.(type) {
	case *gwv1.Gateway:
		return reporter.Gateway(t)
	default:
		return reporter.ListenerSet(listener.ParentGVK, t)
	}
}

func (c Listener) Equals(in Listener) bool {
	// Use versionEquals for Parent (raw *gwv1.Gateway or *gwv1.ListenerSet) so that
	// status-only writes (which bump resourceVersion but not generation) do not cause
	// reflect.DeepEqual to return false and trigger unnecessary re-translations.
	if (c.Parent == nil) != (in.Parent == nil) {
		return false
	}
	// Currently, only Gateway and ListenerSet's Equals() calls Listener.Equals(),
	// and both of those check versionEquals on the Parent before calling Listener.Equals(),
	// so, this versionEquals check is somewhat redundant, but it's safer to have it here in
	// case Listener.Equals() is called directly in the future without a Parent version check.
	if c.Parent != nil && !versionEquals(c.Parent, in.Parent) {
		return false
	}
	return c.ParentGVK == in.ParentGVK &&
		reflect.DeepEqual(c.Listener, in.Listener) && //nolint:krtequals // gwv1.Listener is a large upstream API type with no protos: DeepEqual can only err toward a needless recompute, while a hand-written comparison would miss fields added upstream
		c.AttachedPolicies.Equals(in.AttachedPolicies) &&
		parentRefEquals(c.PolicyAncestorRef, in.PolicyAncestorRef)
}

func parentRefEquals(a, b gwv1.ParentReference) bool {
	return ptr.Equal(a.Group, b.Group) &&
		ptr.Equal(a.Kind, b.Kind) &&
		ptr.Equal(a.Namespace, b.Namespace) &&
		a.Name == b.Name &&
		ptr.Equal(a.SectionName, b.SectionName) &&
		ptr.Equal(a.Port, b.Port)
}

type GatewayForDeployer struct {
	ObjectSource
	// Controller name for the gateway
	ControllerName string
	// All ports from all listeners
	Ports smallset.Set[int32]
}

func (c GatewayForDeployer) ResourceName() string {
	return c.ObjectSource.ResourceName()
}

func (c GatewayForDeployer) Equals(in GatewayForDeployer) bool {
	return c.ObjectSource.Equals(in.ObjectSource) &&
		c.ControllerName == in.ControllerName &&
		slices.Equal(c.Ports.List(), in.Ports.List())
}

type ListenerForDeployer struct {
	Name       gwv1.SectionName
	Port       gwv1.PortNumber
	Parent     types.NamespacedName
	ParentKind string
}

type Gateway struct {
	ObjectSource        `json:",inline"`
	Listeners           Listeners
	AllowedListenerSets GVKListenerSets
	DeniedListenerSets  GVKListenerSets
	Obj                 *gwv1.Gateway

	AttachedListenerPolicies AttachedPolicies
	AttachedHttpPolicies     AttachedPolicies

	PerConnectionBufferLimitBytes *uint32
	FrontendTLSConfig             *FrontendTLSConfigIR
	BackendTLSConfig              *GatewayBackendTLSConfigIR
}

// FrontendTLSConfigIR represents the Gateway-level frontend TLS configuration
type FrontendTLSConfigIR struct {
	// Default client certificate validation configuration for all HTTPS listeners
	DefaultValidation *ClientCertificateValidationIR
	// PerPort client certificate validation configuration, keyed by port number
	PerPortValidation map[gwv1.PortNumber]*ClientCertificateValidationIR

	// The per-port and default configs are independent, so store errors per port and default separately.
	PortErrors map[gwv1.PortNumber]error
	// Error encountered during construction of the default client certificate validation configuration.
	DefaultError error
}

// ClientCertificateValidationIR holds the client certificate validation configuration with references
// CA certificates are fetched later during listener translation
type ClientCertificateValidationIR struct {
	// CACertificateRefs contains references to ConfigMaps or Secrets containing CA certificates
	// +noKrtEquals. Fields are compared in Equal in helper function however linter still complains.
	CACertificateRefs []gwv1.ObjectReference
	// RequireClientCertificate indicates whether client certificates are required
	// +noKrtEquals
	RequireClientCertificate bool
	// AllowInsecureFallback indicates whether untrusted client certificates should
	// still be accepted at the TLS handshake layer.
	// +noKrtEquals
	AllowInsecureFallback bool
}

// GatewayBackendTLSConfigIR represents the Gateway-level backend TLS configuration.
type GatewayBackendTLSConfigIR struct {
	ClientCertificateRef *gwv1.SecretObjectReference
}

// GatewayBackendClientCertificateIR contains the resolved Gateway-scoped backend client identity.
type GatewayBackendClientCertificateIR struct {
	Certificate TLSCertificate
}

func (c GatewayBackendClientCertificateIR) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Certificate string `json:"certificate"`
	}{
		Certificate: "[REDACTED]",
	})
}

func (c *ClientCertificateValidationIR) Equals(in any) bool {
	c2, ok := in.(*ClientCertificateValidationIR)
	if !ok {
		return false
	}
	return equalsClientCertValidationIR(c, c2)
}

func (c Gateway) ResourceName() string {
	return c.ObjectSource.ResourceName()
}

func (c Gateway) Equals(in Gateway) bool {
	return c.ObjectSource.Equals(in.ObjectSource) &&
		ptrEquals(c.PerConnectionBufferLimitBytes, in.PerConnectionBufferLimitBytes) &&
		typedVersionEquals(c.Obj, in.Obj) &&
		c.AttachedListenerPolicies.Equals(in.AttachedListenerPolicies) &&
		c.AttachedHttpPolicies.Equals(in.AttachedHttpPolicies) &&
		c.Listeners.Equals(in.Listeners) &&
		c.AllowedListenerSets.Equals(in.AllowedListenerSets) &&
		c.DeniedListenerSets.Equals(in.DeniedListenerSets) &&
		equalsFrontendTLSConfig(c.FrontendTLSConfig, in.FrontendTLSConfig) &&
		equalsGatewayBackendTLSConfig(c.BackendTLSConfig, in.BackendTLSConfig)
}

func equalsFrontendTLSConfig(a, b *FrontendTLSConfigIR) bool {
	if a == nil || b == nil {
		return a == b
	}
	if !equalsClientCertValidationIR(a.DefaultValidation, b.DefaultValidation) {
		return false
	}
	if len(a.PerPortValidation) != len(b.PerPortValidation) {
		return false
	}
	for port, valA := range a.PerPortValidation {
		valB, ok := b.PerPortValidation[port]
		if !ok || !equalsClientCertValidationIR(valA, valB) {
			return false
		}
	}
	return true
}

func equalsClientCertValidationIR(a, b *ClientCertificateValidationIR) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.RequireClientCertificate != b.RequireClientCertificate {
		return false
	}
	if a.AllowInsecureFallback != b.AllowInsecureFallback {
		return false
	}
	if len(a.CACertificateRefs) != len(b.CACertificateRefs) {
		return false
	}
	for i := range a.CACertificateRefs {
		if !objectRefEqual(a.CACertificateRefs[i], b.CACertificateRefs[i]) {
			return false
		}
	}
	return true
}

func equalsGatewayBackendTLSConfig(a, b *GatewayBackendTLSConfigIR) bool {
	if a == nil || b == nil {
		return a == b
	}
	return secretObjectRefEqual(a.ClientCertificateRef, b.ClientCertificateRef)
}

func equalsGatewayBackendClientCertificate(a, b *GatewayBackendClientCertificateIR) bool {
	if a == nil || b == nil {
		return a == b
	}
	return bytes.Equal(a.Certificate.CA, b.Certificate.CA) &&
		bytes.Equal(a.Certificate.PrivateKey, b.Certificate.PrivateKey) &&
		bytes.Equal(a.Certificate.CertChain, b.Certificate.CertChain)
}

func secretObjectRefEqual(a, b *gwv1.SecretObjectReference) bool {
	if a == nil || b == nil {
		return a == b
	}
	return ptrEquals(a.Group, b.Group) &&
		ptrEquals(a.Kind, b.Kind) &&
		a.Name == b.Name &&
		ptrEquals(a.Namespace, b.Namespace)
}

func objectRefEqual(a, b gwv1.ObjectReference) bool {
	return a.Group == b.Group &&
		a.Kind == b.Kind &&
		a.Name == b.Name &&
		ptrEquals(a.Namespace, b.Namespace)
}

func (c Gateway) HasBackendClientCertificateRef() bool {
	return c.BackendTLSConfig != nil && c.BackendTLSConfig.ClientCertificateRef != nil
}

type BackendRefIR struct {
	// TODO: remove cluster name from here, it's redundant.
	ClusterName string
	Weight      uint32

	// backend could be nil if not found or no ref grant
	BackendObject *BackendObjectIR
	// if nil, error might say why
	Err error
}

// Equals returns true if the two BackendRefIR instances are equal in cluster name, weight, backend object equality, and error.
func (a BackendRefIR) Equals(b BackendRefIR) bool {
	if a.ClusterName != b.ClusterName || a.Weight != b.Weight {
		return false
	}
	if !backendObjectEqual(a.BackendObject, b.BackendObject) {
		return false
	}
	if !errorsEqual(a.Err, b.Err) {
		return false
	}
	return true
}

func backendObjectEqual(a, b *BackendObjectIR) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equals(b)
}

func errorsEqual(a, b error) bool {
	if a == nil || b == nil {
		return errors.Is(a, b)
	}
	return a.Error() == b.Error()
}

// TODO: why is this in backend.go?
type ListenerSet struct {
	ObjectSource `json:",inline"`
	// Version is the API version Obj was read as. With the group and kind in ObjectSource it
	// gives GVK, which is how the kind of a ListenerSet is told: never read it from Obj's
	// TypeMeta, which typed informers leave empty.
	Version   string
	Listeners Listeners
	Obj       client.Object
	// ListenerSet polices are attached to the individual listeners in addition
	// to their specific policies

	// Err contains any error encountered during ListenerSet construction to be used for status reporting
	Err error
}

func (c ListenerSet) ResourceName() string {
	return c.ObjectSource.ResourceName()
}

// GVK returns the kind the ListenerSet was read as. It keys Gateway.AllowedListenerSets and
// Gateway.DeniedListenerSets, and the ListenerSet's status report.
func (c ListenerSet) GVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: c.Group, Version: c.Version, Kind: c.Kind}
}

func (c ListenerSet) Equals(in ListenerSet) bool {
	return c.ObjectSource.Equals(in.ObjectSource) &&
		c.Version == in.Version &&
		versionEquals(c.Obj, in.Obj) &&
		c.Listeners.Equals(in.Listeners) &&
		errorsEqual(c.Err, in.Err)
}

type GVKListenerSets map[schema.GroupVersionKind]ListenerSets

func (c GVKListenerSets) Equals(in GVKListenerSets) bool {
	if len(c) != len(in) {
		return false
	}
	for gvk, ls := range c {
		if !ls.Equals(in[gvk]) {
			return false
		}
	}
	return true
}

// implement marshal json for krt snapshot dump
func (l GVKListenerSets) MarshalJSON() ([]byte, error) {
	m := make(map[string]ListenerSets)
	for gvk, ls := range l {
		m[gvk.String()] = ls
	}
	return json.Marshal(m)
}

type ListenerSets []ListenerSet

func (c ListenerSets) Equals(in ListenerSets) bool {
	if len(c) != len(in) {
		return false
	}
	for i, ls := range c {
		if !ls.Equals(in[i]) {
			return false
		}
	}
	return true
}

type Listeners []Listener

func (c Listeners) Equals(in Listeners) bool {
	if len(c) != len(in) {
		return false
	}
	for i, l := range c {
		if !l.Equals(in[i]) {
			return false
		}
	}
	return true
}

// ParseObjectAnnotations parses common annotations from a Kubernetes object
// and sets the corresponding fields on the BackendObjectIR. If parsing fails, an error is added
// to the backend's errors slice.
func ParseObjectAnnotations(backend *BackendObjectIR, obj metav1.Object) {
	if obj == nil {
		return
	}

	annotations := obj.GetAnnotations()

	// Parse Istio auto-mTLS annotation
	if val, exists := annotations[apiannotations.DisableIstioAutoMTLS]; exists {
		if disabled, err := strconv.ParseBool(val); err != nil {
			// Add error to backend.errors instead of just logging
			backend.Errors = append(backend.Errors, fmt.Errorf("invalid annotation %s value %q: %w", apiannotations.DisableIstioAutoMTLS, val, err))
		} else {
			// Store the parsed value
			backend.DisableIstioAutoMTLS = disabled
		}
	}
}
