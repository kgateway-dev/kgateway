package irtranslator

import (
	"testing"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	"github.com/stretchr/testify/assert"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// shadowMatchOption changes a match built by shadowMatch.
type shadowMatchOption func(*gwv1.HTTPRouteMatch)

func shadowMatch(pathType gwv1.PathMatchType, path string, opts ...shadowMatchOption) gwv1.HTTPRouteMatch {
	match := gwv1.HTTPRouteMatch{Path: &gwv1.HTTPPathMatch{Type: new(pathType), Value: new(path)}}
	for _, opt := range opts {
		opt(&match)
	}
	return match
}

func withMethod(method gwv1.HTTPMethod) shadowMatchOption {
	return func(match *gwv1.HTTPRouteMatch) {
		match.Method = new(method)
	}
}

func withHeader(name, value string) shadowMatchOption {
	return func(match *gwv1.HTTPRouteMatch) {
		match.Headers = append(match.Headers, gwv1.HTTPHeaderMatch{Name: gwv1.HTTPHeaderName(name), Value: value})
	}
}

func withRegexHeader(name, value string) shadowMatchOption {
	return func(match *gwv1.HTTPRouteMatch) {
		match.Headers = append(match.Headers, gwv1.HTTPHeaderMatch{
			Type:  new(gwv1.HeaderMatchRegularExpression),
			Name:  gwv1.HTTPHeaderName(name),
			Value: value,
		})
	}
}

func withQueryParam(name, value string) shadowMatchOption {
	return func(match *gwv1.HTTPRouteMatch) {
		match.QueryParams = append(match.QueryParams, gwv1.HTTPQueryParamMatch{Name: gwv1.HTTPHeaderName(name), Value: value})
	}
}

func withRegexQueryParam(name, value string) shadowMatchOption {
	return func(match *gwv1.HTTPRouteMatch) {
		match.QueryParams = append(match.QueryParams, gwv1.HTTPQueryParamMatch{
			Type:  new(gwv1.QueryParamMatchRegularExpression),
			Name:  gwv1.HTTPHeaderName(name),
			Value: value,
		})
	}
}

func TestCoveringPathKeys(t *testing.T) {
	exact := func(path string) shadowPathKey { return shadowPathKey{exact: true, path: path} }
	prefix := func(path string) shadowPathKey { return shadowPathKey{path: path} }

	tests := []struct {
		name string
		key  shadowPathKey
		want []shadowPathKey
	}{
		{
			name: "root prefix is covered only by itself",
			key:  prefix("/"),
			want: []shadowPathKey{prefix("/")},
		},
		{
			name: "exact root",
			key:  exact("/"),
			want: []shadowPathKey{exact("/"), prefix("/")},
		},
		{
			name: "one segment prefix",
			key:  prefix("/foo"),
			want: []shadowPathKey{prefix("/foo"), prefix("/")},
		},
		{
			name: "prefix is covered by the prefixes that end at its segment boundaries",
			key:  prefix("/foo/bar/baz"),
			want: []shadowPathKey{prefix("/foo/bar/baz"), prefix("/foo/bar"), prefix("/foo"), prefix("/")},
		},
		{
			name: "exact path is covered by the prefix with the same value",
			key:  exact("/foo/bar"),
			want: []shadowPathKey{exact("/foo/bar"), prefix("/foo/bar"), prefix("/foo"), prefix("/")},
		},
		{
			name: "exact path with a trailing slash",
			key:  exact("/foo/"),
			want: []shadowPathKey{exact("/foo/"), prefix("/foo/"), prefix("/foo"), prefix("/")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, coveringPathKeys(tt.key))
		})
	}
}

func TestShadowPathKeyOf(t *testing.T) {
	tests := []struct {
		name  string
		match gwv1.HTTPRouteMatch
		want  shadowPathKey
	}{
		{
			name:  "no path is the root prefix",
			match: gwv1.HTTPRouteMatch{},
			want:  shadowPathKey{path: "/"},
		},
		{
			name:  "prefix",
			match: shadowMatch(gwv1.PathMatchPathPrefix, "/foo"),
			want:  shadowPathKey{path: "/foo"},
		},
		{
			name:  "one trailing slash is trimmed from a prefix",
			match: shadowMatch(gwv1.PathMatchPathPrefix, "/foo/"),
			want:  shadowPathKey{path: "/foo"},
		},
		{
			name:  "root prefix keeps its slash",
			match: shadowMatch(gwv1.PathMatchPathPrefix, "/"),
			want:  shadowPathKey{path: "/"},
		},
		{
			name:  "exact path keeps a trailing slash",
			match: shadowMatch(gwv1.PathMatchExact, "/foo/"),
			want:  shadowPathKey{exact: true, path: "/foo/"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shadowPathKeyOf(tt.match))
		})
	}
}

func TestMatchConditionsCover(t *testing.T) {
	path := func(opts ...shadowMatchOption) gwv1.HTTPRouteMatch {
		return shadowMatch(gwv1.PathMatchPathPrefix, "/", opts...)
	}

	tests := []struct {
		name    string
		earlier gwv1.HTTPRouteMatch
		later   gwv1.HTTPRouteMatch
		want    bool
	}{
		{name: "no conditions on either", earlier: path(), later: path(), want: true},
		{name: "no method covers a method", earlier: path(), later: path(withMethod(gwv1.HTTPMethodGet)), want: true},
		{name: "same method", earlier: path(withMethod(gwv1.HTTPMethodGet)), later: path(withMethod(gwv1.HTTPMethodGet)), want: true},
		{name: "a method does not cover no method", earlier: path(withMethod(gwv1.HTTPMethodGet)), later: path(), want: false},
		{name: "different methods", earlier: path(withMethod(gwv1.HTTPMethodGet)), later: path(withMethod(gwv1.HTTPMethodPost)), want: false},
		{name: "no headers covers a header", earlier: path(), later: path(withHeader("x-env", "prod")), want: true},
		{
			name:    "subset of headers",
			earlier: path(withHeader("x-env", "prod")),
			later:   path(withHeader("x-team", "a"), withHeader("x-env", "prod")),
			want:    true,
		},
		{
			name:    "header names are compared without case",
			earlier: path(withHeader("X-Env", "prod")),
			later:   path(withHeader("x-env", "prod")),
			want:    true,
		},
		{
			name:    "header values are compared with case",
			earlier: path(withHeader("x-env", "Prod")),
			later:   path(withHeader("x-env", "prod")),
			want:    false,
		},
		{name: "a header does not cover no header", earlier: path(withHeader("x-env", "prod")), later: path(), want: false},
		{
			name:    "different header values",
			earlier: path(withHeader("x-env", "prod")),
			later:   path(withHeader("x-env", "dev")),
			want:    false,
		},
		{
			name:    "a header that must be present is not compared with a header value",
			earlier: path(withHeader("x-env", "")),
			later:   path(withHeader("x-env", "prod")),
			want:    false,
		},
		{name: "no query params covers a query param", earlier: path(), later: path(withQueryParam("v", "1")), want: true},
		{
			name:    "subset of query params",
			earlier: path(withQueryParam("v", "1")),
			later:   path(withQueryParam("v", "1"), withQueryParam("debug", "true")),
			want:    true,
		},
		{
			name:    "query param names are compared with case",
			earlier: path(withQueryParam("V", "1")),
			later:   path(withQueryParam("v", "1")),
			want:    false,
		},
		{name: "a query param does not cover no query param", earlier: path(withQueryParam("v", "1")), later: path(), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, matchConditionsCover(tt.earlier, tt.later))
		})
	}
}

func TestMarkShadowedRoutes(t *testing.T) {
	prefix, exact, regex := gwv1.PathMatchPathPrefix, gwv1.PathMatchExact, gwv1.PathMatchRegularExpression

	// wantShadowedBy holds, for each route, the index of the route that shadows it, or
	// -1 when the route is not shadowed. Routes are listed in evaluation order.
	tests := []struct {
		name           string
		matches        []gwv1.HTTPRouteMatch
		wantShadowedBy []int
	}{
		{
			name:           "identical matches",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/t"), shadowMatch(prefix, "/t")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "prefix covers an exact path with the same value",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/foo"), shadowMatch(exact, "/foo")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "prefix covers a longer exact path",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/foo"), shadowMatch(exact, "/foo/bar")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "prefix covers a longer prefix at a segment boundary",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/foo"), shadowMatch(prefix, "/foo/bar")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "prefix does not cover a longer prefix inside a segment",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/foo"), shadowMatch(prefix, "/foobar"), shadowMatch(exact, "/foobar")},
			wantShadowedBy: []int{-1, -1, 1},
		},
		{
			name:           "a prefix with a trailing slash is the same prefix",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/foo/"), shadowMatch(prefix, "/foo")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "root prefix covers every path",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/"), shadowMatch(exact, "/"), shadowMatch(prefix, "/foo/bar")},
			wantShadowedBy: []int{-1, 0, 0},
		},
		{
			name:           "a match with no path is the root prefix",
			matches:        []gwv1.HTTPRouteMatch{{}, shadowMatch(prefix, "/foo")},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name:           "a later match never shadows an earlier one",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(exact, "/foo"), shadowMatch(prefix, "/foo")},
			wantShadowedBy: []int{-1, -1},
		},
		{
			name:           "an exact path does not cover a longer exact path",
			matches:        []gwv1.HTTPRouteMatch{shadowMatch(exact, "/foo"), shadowMatch(exact, "/foo/bar")},
			wantShadowedBy: []int{-1, -1},
		},
		{
			name: "a match with no method covers a method",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo"),
				shadowMatch(prefix, "/foo", withMethod(gwv1.HTTPMethodGet)),
			},
			wantShadowedBy: []int{-1, 0},
		},
		{
			name: "a method does not cover no method",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo", withMethod(gwv1.HTTPMethodGet)),
				shadowMatch(prefix, "/foo"),
			},
			wantShadowedBy: []int{-1, -1},
		},
		{
			name: "fewer header and query param conditions cover more",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo", withHeader("x-env", "prod")),
				shadowMatch(prefix, "/foo/bar", withHeader("x-env", "prod"), withQueryParam("v", "1")),
				shadowMatch(prefix, "/foo/bar", withHeader("x-env", "dev"), withQueryParam("v", "1")),
			},
			wantShadowedBy: []int{-1, 0, -1},
		},
		{
			name: "the earliest covering match is named",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo"),
				shadowMatch(prefix, "/foo/bar"),
				shadowMatch(exact, "/foo/bar"),
			},
			wantShadowedBy: []int{-1, 0, 0},
		},
		{
			name: "a regex path is never marked and never shadows",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(regex, "/foo.*"),
				shadowMatch(regex, "/foo.*"),
				shadowMatch(prefix, "/foo"),
				shadowMatch(regex, "/foo/bar"),
			},
			wantShadowedBy: []int{-1, -1, -1, -1},
		},
		{
			name: "a regex header is never marked and never shadows",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo", withRegexHeader("x-env", "prod|dev")),
				shadowMatch(prefix, "/foo", withRegexHeader("x-env", "prod|dev")),
				shadowMatch(prefix, "/foo"),
				shadowMatch(prefix, "/foo", withRegexHeader("x-env", "prod")),
			},
			wantShadowedBy: []int{-1, -1, -1, -1},
		},
		{
			name: "a regex query param is never marked and never shadows",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo", withRegexQueryParam("v", "[0-9]+")),
				shadowMatch(prefix, "/foo", withRegexQueryParam("v", "[0-9]+")),
			},
			wantShadowedBy: []int{-1, -1},
		},
		{
			name: "a CONNECT match is never marked and never shadows",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/", withMethod(gwv1.HTTPMethodConnect)),
				shadowMatch(prefix, "/", withMethod(gwv1.HTTPMethodConnect)),
			},
			wantShadowedBy: []int{-1, -1},
		},
		{
			name: "a prefix that is not matched by path segment is never marked and never shadows",
			matches: []gwv1.HTTPRouteMatch{
				shadowMatch(prefix, "/foo?x"),
				shadowMatch(prefix, "/foo?x"),
				shadowMatch(exact, "/foo?x/bar"),
			},
			wantShadowedBy: []int{-1, -1, -1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Build one virtual host with a route for each match, in evaluation order.
			routes, final := shadowTestRoutes(tt.matches)

			setRouteOrder(routes, final)
			markShadowedRoutes(routes)

			assert.Equal(t, tt.wantShadowedBy, shadowedByIndexes(routes))
		})
	}
}

func TestMarkShadowedRoutesSkipsRoutesItCannotCompare(t *testing.T) {
	prefix := gwv1.PathMatchPathPrefix
	identical := []gwv1.HTTPRouteMatch{shadowMatch(prefix, "/t"), shadowMatch(prefix, "/t"), shadowMatch(prefix, "/t")}

	t.Run("evaluation order is the order in the virtual host, not the order of translation", func(t *testing.T) {
		// The virtual host lists the routes in the reverse of the order they were recorded in.
		routes, _ := shadowTestRoutes(identical)
		final := newFinalRoutes(&envoyroutev3.VirtualHost{Routes: []*envoyroutev3.Route{routes[2].out, routes[1].out, routes[0].out}})

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Equal(t, []int{2, 2, -1}, shadowedByIndexes(routes))
		assert.Equal(t, []*int{new(2), new(1), new(0)}, []*int{routes[0].order, routes[1].order, routes[2].order})
	})

	t.Run("a route that is not recorded still shadows", func(t *testing.T) {
		routes, final := shadowTestRoutes(identical)
		routes[0].recorded = false

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Equal(t, []int{-1, 0, 0}, shadowedByIndexes(routes))
	})

	t.Run("a route with no source route is not named as the shadowing route", func(t *testing.T) {
		routes, final := shadowTestRoutes(identical)
		routes[0].in.Parent = nil

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Equal(t, []int{-1, -1, 1}, shadowedByIndexes(routes))
	})

	t.Run("a route that produced no Envoy route is skipped", func(t *testing.T) {
		routes, _ := shadowTestRoutes(identical)
		routes[0].out = nil
		final := newFinalRoutes(&envoyroutev3.VirtualHost{Routes: []*envoyroutev3.Route{routes[1].out, routes[2].out}})

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Nil(t, routes[0].order)
		assert.Equal(t, []int{-1, -1, 1}, shadowedByIndexes(routes))
	})

	t.Run("a route removed from the virtual host is skipped", func(t *testing.T) {
		routes, _ := shadowTestRoutes(identical)
		final := newFinalRoutes(&envoyroutev3.VirtualHost{Routes: []*envoyroutev3.Route{routes[1].out, routes[2].out}})

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Nil(t, routes[0].order)
		assert.Equal(t, []int{-1, -1, 1}, shadowedByIndexes(routes))
	})

	t.Run("a route whose Envoy match was changed is skipped", func(t *testing.T) {
		// A plugin added a header condition to the first route's Envoy match.
		routes, final := shadowTestRoutes(identical)
		routes[0].out.Match.Headers = append(routes[0].out.Match.Headers, &envoyroutev3.HeaderMatcher{Name: "x-added"})

		setRouteOrder(routes, final)
		markShadowedRoutes(routes)

		assert.Equal(t, []int{-1, -1, 1}, shadowedByIndexes(routes))
	})
}

// shadowTestRoutes returns one recorded route for each match, and a virtual host that
// lists their Envoy routes in the same order. Route i is rule i of the HTTPRoute
// default/route-<i>.
func shadowTestRoutes(matches []gwv1.HTTPRouteMatch) ([]*recordedRoute, finalRoutes) {
	var routes []*recordedRoute
	vhost := &envoyroutev3.VirtualHost{}
	for i, match := range matches {
		out := &envoyroutev3.Route{Match: translateMatcher(match)}
		vhost.Routes = append(vhost.Routes, out)
		routes = append(routes, &recordedRoute{
			in: ir.HttpRouteRuleMatchIR{
				Match: match,
				Parent: &ir.HttpRouteIR{ObjectSource: ir.ObjectSource{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Namespace: "default",
					Name:      "route-" + string(rune('0'+i)),
				}},
				SpecRuleIndex: i,
			},
			recorded: true,
			out:      out,
		})
	}
	return routes, newFinalRoutes(vhost)
}

// shadowedByIndexes returns, for each route, the index of the route that shadows it,
// or -1 when the route is not shadowed.
func shadowedByIndexes(routes []*recordedRoute) []int {
	indexes := make([]int, 0, len(routes))
	for _, rr := range routes {
		index := -1
		for i, candidate := range routes {
			if rr.shadowedBy == candidate {
				index = i
			}
		}
		indexes = append(indexes, index)
	}
	return indexes
}
