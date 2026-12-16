package irtranslator

import (
	"cmp"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/routeutils"
)

// setRouteOrder finds each route in the virtual host that is sent to the proxy and
// sets its position there.
func setRouteOrder(routes []*recordedRoute, final finalRoutes) {
	for _, rr := range routes {
		if rr.out == nil {
			continue
		}
		out := final.find(rr.out)
		if out == nil {
			continue
		}
		rr.final = out
		rr.order = new(final.position[out])
	}
}

// shadowPathKey identifies a path matcher. A prefix path has no trailing slash,
// except for "/".
type shadowPathKey struct {
	exact bool
	path  string
}

// markShadowedRoutes sets shadowedBy on each route that an earlier route of the same
// virtual host shadows. setRouteOrder must run first.
//
// The check proves shadowing or reports nothing. A route is skipped, as the shadowed
// and as the shadowing route, when its match uses a regular expression or the CONNECT
// method, or when the match sent to the proxy is not the one translated from the
// route's Gateway API match.
func markShadowedRoutes(routes []*recordedRoute) {
	// List the routes the check can reason about, in the order the proxy tries them.
	var programmed []*recordedRoute
	for _, rr := range routes {
		if rr.order != nil && shadowComparable(rr) {
			programmed = append(programmed, rr)
		}
	}
	slices.SortStableFunc(programmed, func(a, b *recordedRoute) int {
		return cmp.Compare(*a.order, *b.order)
	})

	// Compare each route with the earlier routes whose path covers its path.
	earlier := map[shadowPathKey][]*recordedRoute{}
	for _, rr := range programmed {
		key := shadowPathKeyOf(rr.in.Match)
		for _, coveringKey := range coveringPathKeys(key) {
			for _, candidate := range earlier[coveringKey] {
				if rr.shadowedBy != nil && *candidate.order > *rr.shadowedBy.order {
					continue
				}
				if matchConditionsCover(candidate.in.Match, rr.in.Match) {
					rr.shadowedBy = candidate
				}
			}
		}

		// A route with no source HTTPRoute cannot be named as the shadowing route.
		if rr.in.Parent != nil {
			earlier[key] = append(earlier[key], rr)
		}
	}
}

// shadowComparable reports whether the shadowing check can reason about the route.
func shadowComparable(rr *recordedRoute) bool {
	match := rr.in.Match

	// Regular expressions and CONNECT matches are not compared.
	pathType, _ := routeutils.ParsePath(match.Path)
	switch pathType {
	case gwv1.PathMatchExact:
	case gwv1.PathMatchPathPrefix:
		// A prefix that is not sent as a path-separated prefix matches on raw
		// characters, not on path segments. "/" matches every path either way.
		if key := shadowPathKeyOf(match); key.path != "/" && !isValidPathSeparated(key.path) {
			return false
		}
	default:
		return false
	}
	if match.Method != nil && *match.Method == gwv1.HTTPMethodConnect {
		return false
	}
	for _, header := range match.Headers {
		if header.Type != nil && *header.Type != gwv1.HeaderMatchExact {
			return false
		}
	}
	for _, param := range match.QueryParams {
		if param.Type != nil && *param.Type != gwv1.QueryParamMatchExact {
			return false
		}
	}

	// A plugin may have changed the match on the Envoy route.
	return rr.final != nil && proto.Equal(rr.final.GetMatch(), translateMatcher(match))
}

// shadowPathKeyOf returns the path matcher of a match that has an Exact or PathPrefix
// path. The translator ignores one trailing slash on a prefix, so it is trimmed here.
func shadowPathKeyOf(match gwv1.HTTPRouteMatch) shadowPathKey {
	pathType, pathValue := routeutils.ParsePath(match.Path)
	if pathType == gwv1.PathMatchExact {
		return shadowPathKey{exact: true, path: pathValue}
	}
	if len(pathValue) > 1 {
		pathValue = strings.TrimSuffix(pathValue, "/")
	}
	return shadowPathKey{path: pathValue}
}

// coveringPathKeys lists the path matchers that match every path the given matcher
// matches:
//   - the matcher itself
//   - for an exact path, the prefix with the same value
//   - every prefix that ends at a segment boundary of the path, and "/"
func coveringPathKeys(key shadowPathKey) []shadowPathKey {
	keys := []shadowPathKey{key}
	if key.exact {
		keys = append(keys, shadowPathKey{path: key.path})
	}
	for i := len(key.path) - 1; i > 0; i-- {
		if key.path[i] == '/' {
			keys = append(keys, shadowPathKey{path: key.path[:i]})
		}
	}
	if key.path != "/" {
		keys = append(keys, shadowPathKey{path: "/"})
	}
	return keys
}

// matchConditionsCover reports whether every request that satisfies the method, header
// and query parameter conditions of later also satisfies those of earlier. Paths are
// not compared. Neither match may use a regular expression.
func matchConditionsCover(earlier, later gwv1.HTTPRouteMatch) bool {
	// A match with no method accepts every method.
	if earlier.Method != nil && (later.Method == nil || *earlier.Method != *later.Method) {
		return false
	}

	// Each condition of the earlier match must also be a condition of the later match.
	for _, header := range earlier.Headers {
		if !slices.ContainsFunc(later.Headers, func(h gwv1.HTTPHeaderMatch) bool {
			return strings.EqualFold(string(h.Name), string(header.Name)) && h.Value == header.Value
		}) {
			return false
		}
	}
	for _, param := range earlier.QueryParams {
		if !slices.ContainsFunc(later.QueryParams, func(p gwv1.HTTPQueryParamMatch) bool {
			return p.Name == param.Name && p.Value == param.Value
		}) {
			return false
		}
	}
	return true
}
