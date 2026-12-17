package query

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

var (
	ErrNoMatchingListenerHostname = errors.New("no matching listener hostname")
	ErrNoMatchingParent           = errors.New("no matching parent")
	ErrNotAllowedByListeners      = errors.New("not allowed by listeners")
	ErrLocalObjRefMissingKind     = errors.New("localObjRef provided with empty kind")
	ErrCyclicReference            = errors.New("cyclic reference detected while evaluating delegated routes")
	ErrUnresolvedReference        = errors.New("unresolved reference")
	ErrDelegationDepthExceeded    = errors.New("delegation chain exceeds the maximum depth")
	ErrDelegationBudgetExceeded   = errors.New("delegated route expansion limit reached")
)

type Error struct {
	Reason gwv1.RouteConditionReason
	E      error
}

var _ error = &Error{}

// Error implements error.
func (e *Error) Error() string {
	return string(e.Reason)
}

func (e *Error) Unwrap() error {
	return e.E
}

type GroupKindNs struct {
	gk metav1.GroupKind
	ns string
}

func (g *GroupKindNs) GroupKind() (metav1.GroupKind, error) {
	return g.gk, nil
}

func (g *GroupKindNs) Namespace() string {
	return g.ns
}

func NewGroupKindNs(gk metav1.GroupKind, ns string) *GroupKindNs {
	return &GroupKindNs{
		gk: gk,
		ns: ns,
	}
}

type From interface {
	GroupKind() (metav1.GroupKind, error)
	Namespace() string
}

type FromObject struct {
	client.Object
	Scheme *runtime.Scheme
}

func (f FromObject) GroupKind() (metav1.GroupKind, error) {
	scheme := f.Scheme
	from := f.Object
	gvks, isUnversioned, err := scheme.ObjectKinds(from)
	var zero metav1.GroupKind
	if err != nil {
		return zero, fmt.Errorf("failed to get object kind %T", from)
	}
	if isUnversioned {
		return zero, fmt.Errorf("object of type %T is not versioned", from)
	}
	if len(gvks) != 1 {
		return zero, fmt.Errorf("ambigous gvks for %T, %v", f, gvks)
	}
	gvk := gvks[0]
	return metav1.GroupKind{Group: gvk.Group, Kind: gvk.Kind}, nil
}

func (f FromObject) Namespace() string {
	return f.GetNamespace()
}

type GatewayQueries interface {
	GetSecretForRef(kctx krt.HandlerContext, ctx context.Context, fromGk schema.GroupKind, fromns string, secretRef gwv1.SecretObjectReference) (*ir.Secret, error)
	GetConfigMapForRef(kctx krt.HandlerContext, ctx context.Context, fromGk schema.GroupKind, fromns string, configMapRef gwv1.ObjectReference) (*corev1.ConfigMap, error)

	// GetRoutesForGateway finds the top level xRoutes attached to the provided Gateway
	GetRoutesForGateway(kctx krt.HandlerContext, ctx context.Context, gw *ir.Gateway) (*RoutesForGwResult, error)
	// GetRouteChain resolves backends and delegated routes for a the provided xRoute object
	GetRouteChain(kctx krt.HandlerContext,
		ctx context.Context,
		route ir.Route,
		hostnames []string,
		parentRef gwv1.ParentReference,
	) *RouteInfo
}

type RoutesForGwResult struct {
	// key is <parent.Namespace/parent.Name/listener.Name>
	listenerResults map[string]*ListenerResult
	RouteErrors     []*RouteError
	// DelegationExpansionsRefused counts delegated routes left unresolved because the
	// Gateway reached MaxDelegationExpansions.
	DelegationExpansionsRefused int
}

func (r *RoutesForGwResult) GetListenerResult(parent client.Object, listenerName string) *ListenerResult {
	return r.listenerResults[GenerateRouteKey(parent, listenerName)]
}

func (r *RoutesForGwResult) setListenerResult(parent client.Object, listenerName string, result *ListenerResult) {
	r.listenerResults[GenerateRouteKey(parent, listenerName)] = result
}

func (r *RoutesForGwResult) merge(r2 *RoutesForGwResult) {
	maps.Copy(r.listenerResults, r2.listenerResults)
	r.RouteErrors = append(r.RouteErrors, r2.RouteErrors...)
}

type ListenerResult struct {
	Error  error
	Routes []*RouteInfo
}

type RouteError struct {
	Route     ir.Route
	ParentRef gwv1.ParentReference
	Error     Error
}

// NewData wraps a _pointer_ to CommonCollections. We take a reference because
// the queries aren't ready until InitPlugins has been called on the
// CommonCollections.
func NewData(
	collections *collections.CommonCollections,
) GatewayQueries {
	return &gatewayQueries{
		collections: collections,
	}
}

// NewRoutesForGwResult creates and returns a new RoutesForGwResult with initialized fields.
func NewRoutesForGwResult() *RoutesForGwResult {
	return &RoutesForGwResult{
		listenerResults: make(map[string]*ListenerResult),
		RouteErrors:     []*RouteError{},
	}
}

type gatewayQueries struct {
	collections *collections.CommonCollections
}

func parentRefMatchListener(ref *gwv1.ParentReference, l *gwv1.Listener) bool {
	if ref != nil && ref.Port != nil && *ref.Port != l.Port {
		return false
	}
	if ref.SectionName != nil && *ref.SectionName != l.Name {
		return false
	}
	return true
}

// getParentRefsForResource extracts the ParentReferences from the provided object for the provided Gateway.
// Supported object types are:
//
//   - HTTPRoute
//   - TCPRoute
//   - TLSRoute
//   - GRPCRoute
func getParentRefsForResource(resource client.Object, obj ir.Route) []gwv1.ParentReference {
	var ret []gwv1.ParentReference

	for _, pRef := range obj.GetParentRefs() {
		if isParentRefForResource(&pRef, resource, obj.GetNamespace()) {
			ret = append(ret, pRef)
		}
	}

	return ret
}

// isParentRefForResource checks if a ParentReference is associated with the provided resource.
// The resource must either be a Gateway or a ListenerSet
func isParentRefForResource(pRef *gwv1.ParentReference, resource client.Object, defaultNs string) bool {
	if resource == nil || pRef == nil {
		return false
	}

	gvk := resource.GetObjectKind().GroupVersionKind()
	if gvk.Empty() {
		switch resource.(type) {
		case *gwv1.Gateway:
			gvk = wellknown.GatewayGVK
		case *gwv1.ListenerSet:
			gvk = wellknown.ListenerSetGVK
		}
	}

	if pRef.Group != nil && *pRef.Group != gwv1.Group(gvk.Group) {
		return false
	}
	if pRef.Kind != nil && *pRef.Kind != gwv1.Kind(gvk.Kind) {
		return false
	}

	ns := defaultNs
	if pRef.Namespace != nil {
		ns = string(*pRef.Namespace)
	}

	return ns == resource.GetNamespace() && string(pRef.Name) == resource.GetName()
}

func hostnameIntersect(l *gwv1.Listener, routeHostnames []string) (bool, []string) {
	if l == nil {
		return false, nil
	}

	listenerHostname := ""
	if l.Hostname != nil {
		listenerHostname = string(*l.Hostname)
	}

	if len(routeHostnames) == 0 {
		if listenerHostname == "" {
			return true, nil
		}
		return true, []string{listenerHostname}
	}

	if listenerHostname == "" {
		return true, slices.Clone(routeHostnames)
	}

	var hostnames []string
	for _, routeHostname := range routeHostnames {
		intersection, ok := IntersectHostnames(listenerHostname, routeHostname)
		if !ok || slices.Contains(hostnames, intersection) {
			continue
		}
		hostnames = append(hostnames, intersection)
	}

	return len(hostnames) > 0, hostnames
}

func IntersectHostnames(listenerHostname, routeHostname string) (string, bool) {
	if listenerHostname == "" {
		return routeHostname, true
	}
	if routeHostname == "" {
		return listenerHostname, true
	}

	listenerWildcard := strings.HasPrefix(listenerHostname, "*.")
	routeWildcard := strings.HasPrefix(routeHostname, "*.")

	switch {
	case !listenerWildcard && !routeWildcard:
		return listenerHostname, listenerHostname == routeHostname
	case listenerWildcard && !routeWildcard:
		if strings.HasSuffix(routeHostname, listenerHostname[1:]) {
			return routeHostname, true
		}
	case !listenerWildcard && routeWildcard:
		if strings.HasSuffix(listenerHostname, routeHostname[1:]) {
			return listenerHostname, true
		}
	default:
		switch {
		case strings.HasSuffix(listenerHostname[1:], routeHostname[1:]):
			return listenerHostname, true
		case strings.HasSuffix(routeHostname[1:], listenerHostname[1:]):
			return routeHostname, true
		}
	}

	return "", false
}

func (r *gatewayQueries) GetSecretForRef(kctx krt.HandlerContext, ctx context.Context, fromGk schema.GroupKind, fromns string, secretRef gwv1.SecretObjectReference) (*ir.Secret, error) {
	f := krtcollections.From{
		GroupKind: fromGk,
		Namespace: fromns,
	}
	return r.collections.Secrets.GetSecret(kctx, f, secretRef)
}

func (r *gatewayQueries) GetConfigMapForRef(kctx krt.HandlerContext, ctx context.Context, fromGk schema.GroupKind, fromns string, configMapRef gwv1.ObjectReference) (*corev1.ConfigMap, error) {
	f := krtcollections.From{
		GroupKind: fromGk,
		Namespace: fromns,
	}
	return r.collections.ConfigMaps.GetConfigMap(kctx, f, configMapRef)
}
