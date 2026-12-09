package routeutils

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

type SortableRoute struct {
	// Route points at the caller's rule IR, which is several hundred bytes; ToRoutes copies it out.
	Route       *ir.HttpRouteRuleMatchIR
	RouteObject metav1.Object
	// RouteHostname is the route's own hostname that produced the virtual host
	// this route is sorted in, or "" when the route has no hostnames. Routes
	// whose hostnames intersect with the listener hostname to the same virtual
	// host are ordered by the specificity of this hostname.
	RouteHostname string
	Idx           int
}

type SortableRoutes []*SortableRoute

// CompareTo compares two SortableRoutes for ordering.
// Returns -1 if a should sort before b, 1 if after, 0 if equal.
// Higher precedence weight sorts first; for equal weight, the more specific
// route hostname sorts first, and then route match specificity is compared.
func (a *SortableRoute) CompareTo(b *SortableRoute) int {
	if a.Route.PrecedenceWeight != b.Route.PrecedenceWeight {
		if a.Route.PrecedenceWeight > b.Route.PrecedenceWeight {
			return -1
		}
		return 1
	}
	if c := CompareHostnameSpecificity(a.RouteHostname, b.RouteHostname); c != 0 {
		return c
	}
	// routeWrapperLessFunc returns true if a is lower priority than b
	if routeWrapperLessFunc(a, b) {
		return 1
	}
	if routeWrapperLessFunc(b, a) {
		return -1
	}
	return 0
}

func (a SortableRoutes) ToRoutes() []ir.HttpRouteRuleMatchIR {
	routes := make([]ir.HttpRouteRuleMatchIR, 0, len(a))
	for _, route := range a {
		routes = append(routes, *route.Route)
	}
	return routes
}

func ToSortable(obj metav1.Object, routeHostname string, routes []ir.HttpRouteRuleMatchIR) SortableRoutes {
	wrappers := make(SortableRoutes, 0, len(routes))
	for i := range routes {
		wrappers = append(wrappers, &SortableRoute{
			Route:         &routes[i],
			RouteObject:   obj,
			RouteHostname: routeHostname,
			Idx:           i,
		})
	}
	return wrappers
}

func ParsePath(path *gwv1.HTTPPathMatch) (gwv1.PathMatchType, string) {
	pathType := gwv1.PathMatchPathPrefix
	pathValue := "/"
	if path != nil && path.Type != nil {
		pathType = *path.Type
	}
	if path != nil && path.Value != nil {
		pathValue = *path.Value
	}
	return pathType, pathValue
}

func lessPath(a, b *gwv1.HTTPPathMatch) *bool {
	atype, avalue := ParsePath(a)
	btype, bvalue := ParsePath(b)

	switch atype {
	case gwv1.PathMatchPathPrefix:
		// If they are both prefix, then check length
		switch btype {
		case gwv1.PathMatchPathPrefix:
			if len(avalue) != len(bvalue) {
				return new(len(avalue) < len(bvalue))
			}
		// Exact and Regex always takes precedence over prefix
		case gwv1.PathMatchExact, gwv1.PathMatchRegularExpression:
			return new(true)
		}

	case gwv1.PathMatchExact:
		switch btype {
		case gwv1.PathMatchExact:
			if len(avalue) != len(bvalue) {
				return new(len(avalue) < len(bvalue))
			}

		// Exact always takes precedence over regex and prefix
		case gwv1.PathMatchRegularExpression, gwv1.PathMatchPathPrefix:
			return new(false)
		}

	case gwv1.PathMatchRegularExpression:
		switch btype {
		// Regex always takes precedence over prefix
		case gwv1.PathMatchPathPrefix:
			return new(false)
		// Exact always takes precedence over regex
		case gwv1.PathMatchExact:
			return new(true)
		case gwv1.PathMatchRegularExpression:
			// Don't prioritize one regex over another based on their lengths
			// as it doesn't make sense to do so and would be quite arbitrary,
			// so prioritize on the remaining criteria evaluated below instead.
		}
	}
	// TODO: log dpanic here, this should never happen
	return nil
}

// Return true if A is lower priority than B
// https://gateway-api.sigs.k8s.io/reference/spec/#gateway.networking.k8s.io%2fv1.HTTPRouteRule
func routeWrapperLessFunc(wrapperA, wrapperB *SortableRoute) bool {
	// We know there's always a single matcher because of the route translator below
	matchA, matchB := wrapperA.Route.Match, wrapperB.Route.Match

	pathCompare := lessPath(matchA.Path, matchB.Path)
	if pathCompare != nil {
		return *pathCompare
	}

	// If this matcher doesn't have a method match, then it's lower priority
	if (matchA.Method == nil) != (matchB.Method == nil) {
		return matchB.Method != nil
	}

	if len(matchA.Headers) != len(matchB.Headers) {
		return len(matchA.Headers) < len(matchB.Headers)
	}

	if len(matchA.QueryParams) != len(matchB.QueryParams) {
		return len(matchA.QueryParams) < len(matchB.QueryParams)
	}

	wrapperASource := wrapperA.RouteObject
	wrapperBSource := wrapperB.RouteObject

	// Compare the 2 objects
	if !wrapperASource.GetCreationTimestamp().Time.Equal(wrapperBSource.GetCreationTimestamp().Time) {
		return wrapperASource.GetCreationTimestamp().After(wrapperBSource.GetCreationTimestamp().Time)
	}
	if wrapperASource.GetName() != wrapperBSource.GetName() || wrapperASource.GetNamespace() != wrapperBSource.GetNamespace() {
		return types.NamespacedName{Namespace: wrapperASource.GetNamespace(), Name: wrapperASource.GetName()}.String() >
			types.NamespacedName{Namespace: wrapperBSource.GetNamespace(), Name: wrapperBSource.GetName()}.String()
	}

	// If these are delegated routes, compare their sources
	if wrapperA.Route.DelegatingParent != nil {
		wrapperASource = wrapperA.Route.Parent.SourceObject
	}
	if wrapperB.Route.DelegatingParent != nil {
		wrapperBSource = wrapperB.Route.Parent.SourceObject
	}
	// Repeat the object comparison but with original sources
	if !wrapperASource.GetCreationTimestamp().Time.Equal(wrapperBSource.GetCreationTimestamp().Time) {
		return wrapperASource.GetCreationTimestamp().After(wrapperBSource.GetCreationTimestamp().Time)
	}
	if wrapperASource.GetName() != wrapperBSource.GetName() || wrapperASource.GetNamespace() != wrapperBSource.GetNamespace() {
		return types.NamespacedName{Namespace: wrapperASource.GetNamespace(), Name: wrapperASource.GetName()}.String() >
			types.NamespacedName{Namespace: wrapperBSource.GetNamespace(), Name: wrapperBSource.GetName()}.String()
	}

	return wrapperA.Idx > wrapperB.Idx
}
