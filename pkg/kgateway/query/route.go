package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apilabels "github.com/kgateway-dev/kgateway/v2/api/labels"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/utils"
	delegationutils "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils/delegation"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// RouteInfo contains pre-resolved backends (Services, Upstreams and delegated xRoutes)
// This allows all querying to happen upfront, and detailed logic for delegation to happen
// as part of translation.
const (
	// maxDelegationDepth bounds the length of one delegation chain. A chain
	// longer than this is a misconfiguration, not a legitimate layout.
	maxDelegationDepth = 16
	// maxDelegationExpansions bounds the work of resolving one resource's
	// routes. Delegation is resolved as a tree, and a route reached through
	// many parents expands once per path, so width and depth multiply; the
	// budget keeps a hostile or accidental graph from exhausting the process.
	maxDelegationExpansions = 10_000
)

// delegationBudget is shared by every route resolved in one pass.
type delegationBudget struct {
	remaining int
}

func newDelegationBudget() *delegationBudget {
	return newDelegationBudgetWithLimit(maxDelegationExpansions)
}

func newDelegationBudgetWithLimit(limit int) *delegationBudget {
	return &delegationBudget{remaining: limit}
}

// take reports whether another expansion may run.
func (b *delegationBudget) take() bool {
	if b == nil {
		return true
	}
	if b.remaining <= 0 {
		return false
	}
	b.remaining--
	return true
}

type RouteInfo struct {
	// Object is the generic route object which could be HTTPRoute, TCPRoute, etc.
	Object ir.Route

	// ParentRef points to the Gateway (and optionally Listener) or HTTPRoute.
	ParentRef gwv1.ParentReference

	// ParentRef points to the Gateway (and optionally Listener).
	ListenerParentRef gwv1.ParentReference

	// hostnameOverrides can replace the HTTPRoute hostnames with those that intersect
	// the attached listener's hostname(s).
	HostnameOverrides []string

	// Children contains all delegate HTTPRoutes referenced in any rule of this
	// HTTPRoute, keyed by the backend ref for easy lookup.
	// This tree structure can have cyclic references. Check them when recursing through the tree.
	Children BackendMap[[]*RouteInfo]
}

// GetKind returns the kind of the route.
func (r RouteInfo) GetKind() string {
	return r.Object.GetGroupKind().Kind
}

// GetName returns the name of the route.
func (r RouteInfo) GetName() string {
	return r.Object.GetName()
}

// GetNamespace returns the namespace of the route.
func (r RouteInfo) GetNamespace() string {
	return r.Object.GetNamespace()
}

// Hostnames returns the hostname overrides if they exist, otherwise it returns
// the hostnames specified in the HTTPRoute.
func (r *RouteInfo) Hostnames() []string {
	if len(r.HostnameOverrides) > 0 {
		return r.HostnameOverrides
	}

	httpRoute, ok := r.Object.(*ir.HttpRouteIR)
	if !ok {
		return []string{}
	}

	if httpRoute.Hostnames != nil {
		return httpRoute.Hostnames
	}
	return []string{}
}

// GetChildrenForRef fetches child routes for a given BackendObjectReference.
func (r *RouteInfo) GetChildrenForRef(backendRef ir.ObjectSource) ([]*RouteInfo, error) {
	return r.Children.get(backendRef)
}

// Clone creates a deep copy of the RouteInfo object.
func (r *RouteInfo) Clone() *RouteInfo {
	return cloneRouteInfoWithVariants(r, nil)
}

// UniqueRouteName returns a unique name for the route based on the route kind, name, namespace,
// and the given indexes.
func (r *RouteInfo) UniqueRouteName(ruleIdx, matchIdx int, ruleName string) string {
	if ruleName == "" {
		return strings.ToLower(r.GetKind()) + "-" + r.GetName() + "-" + r.GetNamespace() + "-" + strconv.Itoa(ruleIdx) + "-" + strconv.Itoa(matchIdx)
	}
	return strings.ToLower(r.GetKind()) + "-" + r.GetName() + "-" + r.GetNamespace() + "-" + strconv.Itoa(ruleIdx) + "-" + strconv.Itoa(matchIdx) + "-" + ruleName
}

// GetRouteChain recursively resolves all backends for the given route object.
// It handles delegation of HTTPRoutes and resolves child routes.
func (r *gatewayQueries) GetRouteChain(
	kctx krt.HandlerContext,
	ctx context.Context,
	route ir.Route,
	hostnames []string,
	parentRef gwv1.ParentReference,
) *RouteInfo {
	return r.getRouteChain(kctx, ctx, route, hostnames, parentRef, newDelegationBudget())
}

// getRouteChain resolves one root route with the given budget. Callers resolving
// several routes in one pass share a budget so the work stays bounded across
// them, not per route.
func (r *gatewayQueries) getRouteChain(
	kctx krt.HandlerContext,
	ctx context.Context,
	route ir.Route,
	hostnames []string,
	parentRef gwv1.ParentReference,
	budget *delegationBudget,
) *RouteInfo {
	var children BackendMap[[]*RouteInfo]

	// parentRef comes straight from route's own spec.parentRefs, so Group, Kind,
	// and Namespace may be nil/empty when the user relied on Gateway API's implicit
	// defaults (Group=gateway.networking.k8s.io, Kind=Gateway, Namespace=route's own
	// namespace). Apply those defaults here, once, at the top of the chain, so
	// descendant delegated routes -- which inherit this same parentRef unchanged --
	// report status against the correct ancestor instead of re-deriving (and
	// potentially misresolving) it from their own, different, namespace later.
	defaultedParentRef := defaultParentRef(parentRef, route.GetNamespace())

	switch typedRoute := route.(type) {
	case *ir.HttpRouteIR:
		children = r.getDelegatedChildren(kctx, defaultedParentRef, typedRoute, sets.New[types.NamespacedName](), budget, 0)
	case *ir.TcpRouteIR:
		// TODO (danehans): Should TCPRoute delegation support be added in the future?
	case *ir.TlsRouteIR:
	default:
		return nil
	}

	return &RouteInfo{
		Object:            route,
		HostnameOverrides: hostnames,
		ParentRef:         parentRef,
		ListenerParentRef: defaultedParentRef,
		Children:          children,
	}
}

// defaultParentRef fills in a ParentReference's Group, Kind, and Namespace with
// Gateway API's implicit defaults (Group=gateway.networking.k8s.io, Kind=Gateway,
// Namespace=routeNamespace) wherever the route left them unset.
func defaultParentRef(ref gwv1.ParentReference, routeNamespace string) gwv1.ParentReference {
	if ref.Group == nil {
		group := gwv1.Group(wellknown.GatewayGroup)
		ref.Group = &group
	}
	if ref.Kind == nil {
		kind := gwv1.Kind(wellknown.GatewayKind)
		ref.Kind = &kind
	}
	if ref.Namespace == nil && routeNamespace != "" {
		ns := gwv1.Namespace(routeNamespace)
		ref.Namespace = &ns
	}
	return ref
}

func (r *gatewayQueries) allowedRoutes(resource client.Object, l *gwv1.Listener) (func(krt.HandlerContext, string) bool, []metav1.GroupKind, error) {
	allowedKinds := defaultAllowedRouteKinds(l)

	allowedNs := krtcollections.SameNamespace(resource.GetNamespace())
	if ar := l.AllowedRoutes; ar != nil {
		// Override the allowed route kinds if specified in AllowedRoutes
		if ar.Kinds != nil {
			explicitKinds := make([]metav1.GroupKind, 0, len(ar.Kinds))
			for _, k := range ar.Kinds {
				gk := metav1.GroupKind{Kind: string(k.Kind)}
				if k.Group != nil {
					gk.Group = string(*k.Group)
				} else {
					gk.Group = gwv1.GroupName
				}
				explicitKinds = append(explicitKinds, gk)
			}
			allowedKinds = filterSupportedRouteKinds(explicitKinds, allowedKinds)
		}

		// Determine the allowed namespaces if specified
		if ar.Namespaces != nil && ar.Namespaces.From != nil {
			switch *ar.Namespaces.From {
			case gwv1.NamespacesFromAll:
				allowedNs = krtcollections.AllNamespace()
			case gwv1.NamespacesFromSelector:
				if ar.Namespaces.Selector == nil {
					return nil, nil, errors.New("selector must be set")
				}
				selector, err := metav1.LabelSelectorAsSelector(ar.Namespaces.Selector)
				if err != nil {
					return nil, nil, err
				}
				allowedNs = krtcollections.NamespaceSelector(r.collections.Namespaces, selector)
			}
		}
	}

	return allowedNs, allowedKinds, nil
}

func defaultAllowedRouteKinds(l *gwv1.Listener) []metav1.GroupKind {
	switch l.Protocol {
	case gwv1.HTTPSProtocolType, gwv1.HTTPProtocolType:
		return []metav1.GroupKind{
			{Kind: wellknown.HTTPRouteKind, Group: gwv1.GroupName},
			{Kind: wellknown.GRPCRouteKind, Group: gwv1.GroupName},
		}
	case gwv1.TLSProtocolType:
		if l.TLS != nil && l.TLS.Mode != nil && *l.TLS.Mode == gwv1.TLSModeTerminate {
			return []metav1.GroupKind{
				{Kind: wellknown.TLSRouteKind, Group: gwv1.GroupName},
				{Kind: wellknown.TCPRouteKind, Group: gwv1.GroupName},
			}
		}
		return []metav1.GroupKind{{Kind: wellknown.TLSRouteKind, Group: gwv1.GroupName}}
	case gwv1.TCPProtocolType:
		return []metav1.GroupKind{{Kind: wellknown.TCPRouteKind, Group: gwv1.GroupName}}
	case gwv1.UDPProtocolType:
		return []metav1.GroupKind{{}}
	default:
		// allow custom protocols to work
		return []metav1.GroupKind{{Kind: wellknown.HTTPRouteKind, Group: gwv1.GroupName}}
	}
}

func filterSupportedRouteKinds(requested, supported []metav1.GroupKind) []metav1.GroupKind {
	filtered := make([]metav1.GroupKind, 0, len(requested))
	for _, requestedKind := range requested {
		if slices.Contains(supported, requestedKind) {
			filtered = append(filtered, requestedKind)
		}
	}
	return filtered
}

func (r *gatewayQueries) getDelegatedChildren(
	kctx krt.HandlerContext,
	listenerRef gwv1.ParentReference,
	parent *ir.HttpRouteIR,
	visited sets.Set[types.NamespacedName],
	budget *delegationBudget,
	depth int,
) BackendMap[[]*RouteInfo] {
	parentRef := namespacedName(parent)
	// `visited` is used to detect cyclic references to routes in the delegation chain.
	// It is important to remove the route from the set once all its children have been evaluated
	// in the recursion stack, because a route may have multiple parents that have the same ancestor:
	// e.g., A -> B1, A -> B2, B1 -> C, B2 -> C. So in this case, even though C is visited twice,
	// the delegation chain is valid as it is evaluated only once for each parent.
	visited.Insert(parentRef)
	defer visited.Delete(parentRef)

	children := NewBackendMap[[]*RouteInfo]()
	// Once the budget is exhausted, no later ref is expanded. The loop still
	// records ErrDelegationBudgetExceeded for each of them, so callers report the
	// real cause instead of falling back to ErrUnresolvedReference.
	budgetExhausted := false
	for _, parentRule := range parent.Rules {
		for _, backendRef := range parentRule.Backends {
			// Check if the backend reference is an HTTPRoute
			if backendRef.Delegate == nil {
				continue
			}
			ref := *backendRef.Delegate
			if budgetExhausted {
				children.AddError(ref, delegationBudgetExceededErr(ref, parentRef))
				continue
			}
			var refChildren []*RouteInfo
			// Fetch child routes based on the backend reference
			referencedRoutes, err := r.fetchRoutesByRef(kctx, backendRef)
			if err != nil {
				children.AddError(ref, err)
				continue
			}
			for _, childRoute := range referencedRoutes {
				childRef := namespacedName(&childRoute)

				// ignore routes that are not attached to the parent
				if !delegationutils.ChildRouteCanAttachToParentRef(childRoute.Namespace, childRoute.ParentRefs, parentRef) {
					continue
				}

				if visited.Has(childRef) {
					err := fmt.Errorf("ignoring child route %s for parent %s: %w", childRef, parentRef, ErrCyclicReference)
					children.AddError(ref, err)
					// Don't resolve invalid child route
					continue
				}

				if depth+1 >= maxDelegationDepth {
					err := fmt.Errorf("ignoring child route %s of parent %s: %w", childRef, parentRef, ErrDelegationDepthExceeded)
					children.AddError(ref, err)
					continue
				}

				if !budget.take() {
					budgetExhausted = true
					children.AddError(ref, delegationBudgetExceededErr(ref, parentRef))
					continue
				}

				// Recursively get the route chain for each child route
				routeInfo := &RouteInfo{
					Object:            &childRoute,
					ParentRef:         childParentRef(&childRoute, parentRef),
					ListenerParentRef: listenerRef,
					Children:          r.getDelegatedChildren(kctx, listenerRef, &childRoute, visited, budget, depth+1),
				}
				refChildren = append(refChildren, routeInfo)
			}
			// Add the resolved children routes to the backend map
			children.Add(ref, refChildren)
		}
	}
	return children
}

// delegationBudgetExceededErr is the error recorded for a delegate ref that the
// exhausted budget refused to expand.
func delegationBudgetExceededErr(ref ir.ObjectSource, parent types.NamespacedName) error {
	return fmt.Errorf("ignoring delegate %s/%s of parent %s: %w", ref.Namespace, ref.Name, parent, ErrDelegationBudgetExceeded)
}

// childParentRef returns the ParentReference a delegatee (child) route is attached to its parent by,
// and under which its status is reported. When the child names the parent in its parentRefs, that
// reference is used exactly as written: route status is built by looking up the spec's parentRefs,
// so a synthesized reference that differs from it (e.g. by an explicit namespace the user omitted)
// would leave the child without status. Otherwise the child attached implicitly and a fully
// qualified reference is synthesized.
func childParentRef(child *ir.HttpRouteIR, parent types.NamespacedName) gwv1.ParentReference {
	if ref, ok := delegationutils.MatchingParentRef(child.Namespace, child.ParentRefs, parent); ok {
		return ref
	}
	return gwv1.ParentReference{
		Group:     new(gwv1.Group(wellknown.GatewayGroup)),
		Kind:      new(gwv1.Kind(wellknown.HTTPRouteKind)),
		Namespace: new(gwv1.Namespace(parent.Namespace)),
		Name:      gwv1.ObjectName(parent.Name),
	}
}

// fetchRoutesByRef fetches the routes referenced by HTTPBackendOrDelegate
// NOTE: it DOES NOT check if the route attaches to the parent if it delegates to
// another HTTPRoute (checked in getDelegatedChildren)
func (r *gatewayQueries) fetchRoutesByRef(
	kctx krt.HandlerContext,
	backend ir.HttpBackendOrDelegate,
) ([]ir.HttpRouteIR, error) {
	if backend.Delegate == nil {
		return nil, nil
	}
	backendRef := *backend.Delegate
	delegatedNs := backendRef.Namespace

	var refChildren []ir.HttpRouteIR
	// If the ref is a label selector, fetch routes by label selector
	if isDelegationLabelSelectorRef(backendRef) {
		selector := krtcollections.HTTPRouteSelector{
			LabelValue: backendRef.Name,
		}
		// If a wildcard namespace is not specified, restrict the Fetch to the delegatedNs namespace,
		// otherwise Fetch routes using the label selector in all namespaces
		if delegatedNs != apilabels.DelegationLabelSelectorWildcardNamespace {
			selector.Namespace = delegatedNs
		}
		routes := r.collections.Routes.FetchHTTPRoutesBySelector(kctx, selector)
		refChildren = append(refChildren, routes...)
	} else {
		if string(backendRef.Name) == "" || string(backendRef.Name) == "*" {
			// Handle wildcard references by listing all HTTPRoutes in the specified namespace
			routes := r.collections.Routes.FetchHTTPRoutesBySelector(kctx, krtcollections.HTTPRouteSelector{
				Namespace: delegatedNs,
			})
			refChildren = append(refChildren, routes...)
		} else {
			// Lookup a specific child route by its name
			route := r.collections.Routes.FetchHttp(kctx, delegatedNs, string(backendRef.Name))
			if route == nil {
				return nil, ErrUnresolvedReference
			}
			refChildren = append(refChildren, *route)
		}
	}

	// Check if no child routes were resolved and log an error if needed
	if len(refChildren) == 0 {
		return nil, ErrUnresolvedReference
	}

	return refChildren, nil
}

func (r *gatewayQueries) GetRoutesForResource(kctx krt.HandlerContext, ctx context.Context, resource client.Object) (*RoutesForGwResult, error) {
	nns := types.NamespacedName{
		Namespace: resource.GetNamespace(),
		Name:      resource.GetName(),
	}

	// Process each route
	ret := NewRoutesForGwResult()
	// One budget for every route of this resource: delegation is resolved as a
	// tree, so a per-route budget would multiply the work by the route count.
	budget := newDelegationBudget()

	gvk := resource.GetObjectKind().GroupVersionKind()
	if gvk.Empty() {
		switch resource.(type) {
		case *gwv1.Gateway:
			gvk = wellknown.GatewayGVK
		case *gwv1.ListenerSet:
			gvk = wellknown.ListenerSetGVK
		}
	}

	routes := r.collections.Routes.RoutesFor(kctx, nns, gvk.Group, gvk.Kind)

	for _, route := range routes {
		if err := r.processRoute(kctx, ctx, resource, route, ret, budget); err != nil {
			return nil, err
		}
	}

	return ret, nil
}

func (r *gatewayQueries) GetRoutesForGateway(kctx krt.HandlerContext, ctx context.Context, gw *ir.Gateway) (*RoutesForGwResult, error) {
	routes, err := r.GetRoutesForResource(kctx, ctx, gw.Obj)
	if err != nil {
		return nil, err
	}

	for _, gvkLS := range gw.AllowedListenerSets {
		for _, ls := range gvkLS {
			lsRoutes, err := r.GetRoutesForResource(kctx, ctx, ls.Obj)
			if err != nil {
				return nil, err
			}
			routes.merge(lsRoutes)
		}
	}

	return routes, nil
}

func GenerateRouteKey(parent client.Object, listenerName string) string {
	if parent == nil {
		return listenerName
	}
	if _, ok := parent.(*gwv1.Gateway); ok {
		return listenerName
	}
	return parent.GetNamespace() + "/" + parent.GetName() + "/" + listenerName
}

func getListeners(resource client.Object) ([]gwv1.Listener, error) {
	var listeners []gwv1.Listener
	switch typed := resource.(type) {
	case *gwv1.Gateway:
		listeners = typed.Spec.Listeners
	case *gwv1.ListenerSet:
		listeners = utils.ToListenerSlice(typed.Spec.Listeners)
	case krtcollections.ListenerCollection:
		listeners = typed.GetListeners()
	default:
		return nil, errors.New("unknown type")
	}
	return listeners, nil
}

func (r *gatewayQueries) processRoute(
	kctx krt.HandlerContext,
	ctx context.Context,
	resource client.Object,
	route ir.Route,
	ret *RoutesForGwResult,
	budget *delegationBudget,
) error {
	refs := getParentRefsForResource(resource, route)
	routeKind := route.GetGroupKind().Kind

	for _, ref := range refs {
		anyRoutesAllowed := false
		anyListenerMatched := false
		anyHostsMatch := false

		listeners, err := getListeners(resource)
		if err != nil {
			return err
		}

		for _, l := range listeners {
			lr := ret.GetListenerResult(resource, string(l.Name))
			if lr == nil {
				lr = &ListenerResult{}
				ret.setListenerResult(resource, string(l.Name), lr)
			}

			allowedNs, allowedKinds, err := r.allowedRoutes(resource, &l)
			if err != nil {
				lr.Error = err
				continue
			}

			// Check if the kind of the route is allowed by the listener
			if !isKindAllowed(routeKind, allowedKinds) {
				continue
			}

			// Check if the namespace of the route is allowed by the listener
			if !allowedNs(kctx, route.GetNamespace()) {
				continue
			}
			anyRoutesAllowed = true

			// Check if the listener matches the route's parent reference
			if !parentRefMatchListener(&ref, &l) {
				continue
			}
			anyListenerMatched = true

			// If the route is an HTTP or TLS Route, check the hostname intersection
			var hostnames []string
			if routeKind == wellknown.HTTPRouteKind {
				if hr, ok := route.(*ir.HttpRouteIR); ok {
					var ok bool
					ok, hostnames = hostnameIntersect(&l, hr.GetHostnames())
					if !ok {
						continue
					}
					anyHostsMatch = true
				}
			}
			if routeKind == wellknown.TLSRouteKind {
				if tr, ok := route.(*ir.TlsRouteIR); ok {
					var ok bool
					ok, hostnames = hostnameIntersect(&l, tr.GetHostnames())
					if !ok {
						continue
					}
					anyHostsMatch = true
				}
			}
			if routeKind == wellknown.GRPCRouteKind {
				if gr, ok := route.(*ir.HttpRouteIR); ok {
					var ok bool
					ok, hostnames = hostnameIntersect(&l, gr.GetHostnames())
					if !ok {
						continue
					}
					anyHostsMatch = true
				}
			}

			// If all checks pass, add the route to the listener result
			lr.Routes = append(lr.Routes, r.getRouteChain(kctx, ctx, route, hostnames, ref, budget))
		}

		// Handle route errors based on checks
		if !anyRoutesAllowed {
			ret.RouteErrors = append(ret.RouteErrors, &RouteError{
				Route:     route,
				ParentRef: ref,
				Error:     Error{E: ErrNotAllowedByListeners, Reason: gwv1.RouteReasonNotAllowedByListeners},
			})
		} else if !anyListenerMatched {
			ret.RouteErrors = append(ret.RouteErrors, &RouteError{
				Route:     route,
				ParentRef: ref,
				Error:     Error{E: ErrNoMatchingParent, Reason: gwv1.RouteReasonNoMatchingParent},
			})
		} else if (routeKind == wellknown.HTTPRouteKind || routeKind == wellknown.TLSRouteKind || routeKind == wellknown.GRPCRouteKind) && !anyHostsMatch {
			ret.RouteErrors = append(ret.RouteErrors, &RouteError{
				Route:     route,
				ParentRef: ref,
				Error:     Error{E: ErrNoMatchingListenerHostname, Reason: gwv1.RouteReasonNoMatchingListenerHostname},
			})
		}
	}

	return nil
}

// isKindAllowed is a helper function to check if a kind is allowed.
func isKindAllowed(routeKind string, allowedKinds []metav1.GroupKind) bool {
	for _, kind := range allowedKinds {
		if kind.Kind == routeKind {
			return true
		}
	}
	return false
}

type Namespaced interface {
	GetName() string
	GetNamespace() string
}

func namespacedName(o Namespaced) types.NamespacedName {
	return types.NamespacedName{Name: o.GetName(), Namespace: o.GetNamespace()}
}

// isDelegationLabelSelectorRef checks if ObjectSource is an HTTPRoute delegation label selector
func isDelegationLabelSelectorRef(ref ir.ObjectSource) bool {
	return ref.Group+"/"+ref.Kind == apilabels.DelegationLabelSelector
}
