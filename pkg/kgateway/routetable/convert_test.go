package routetable

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const testInstallNamespace = "kgateway-system"

var testGateway = types.NamespacedName{Namespace: "infra", Name: "gw"}

func httpRouteRef(namespace, name string) ir.RouteTableObjectRef {
	return ir.RouteTableObjectRef{Group: gwv1.GroupName, Kind: "HTTPRoute", Namespace: namespace, Name: name}
}

func httpRouteReference(namespace, name string) kgateway.RouteTableObjectReference {
	return kgateway.RouteTableObjectReference{
		Group:     new(gwv1.GroupName),
		Kind:      new("HTTPRoute"),
		Namespace: new(namespace),
		Name:      new(name),
	}
}

func prefixMatch(path string) gwv1.HTTPRouteMatch {
	return gwv1.HTTPRouteMatch{Path: &gwv1.HTTPPathMatch{Type: new(gwv1.PathMatchPathPrefix), Value: new(path)}}
}

func prefixHTTPMatch(path string) kgateway.RouteTableHTTPMatch {
	return kgateway.RouteTableHTTPMatch{Path: kgateway.RouteTablePathMatch{Type: "PathPrefix", Value: path}}
}

// testServer returns a server of the test Gateway's "http" listener.
func testServer(name, hostname string) ir.RouteTableServer {
	return ir.RouteTableServer{
		Name: name,
		Listener: ir.RouteTableObjectRef{
			Group:       gwv1.GroupName,
			Kind:        "Gateway",
			Namespace:   testGateway.Namespace,
			Name:        testGateway.Name,
			SectionName: "http",
		},
		Hostname: hostname,
		Port:     80,
		Protocol: "HTTP",
	}
}

// testTable returns a route table with two routes:
//   - infra/parent, with one forwarded match on both servers
//   - a/child, reached through infra/parent rule 0, with one shadowed match and one
//     dropped match on the "example" server
func testTable() ir.GatewayRouteTable {
	trafficPolicy := ir.RouteTableObjectRef{Group: "gateway.kgateway.dev", Kind: "TrafficPolicy", Namespace: "infra", Name: "tp"}
	return ir.GatewayRouteTable{
		Gateway: testGateway,
		Servers: []ir.RouteTableServer{
			testServer("example", "example.com"),
			{
				Name:     "other",
				Listener: testServer("other", "").Listener,
				Hostname: "other.example.com",
				Port:     80,
				Protocol: "HTTP",
				Policies: []ir.RouteTablePolicy{{Ref: trafficPolicy, Fields: []string{"cors"}}},
				Replaced: true,
				Message:  "invalid virtual host",
			},
		},
		Routes: []ir.RouteTableRoute{
			{
				Route:     httpRouteRef("infra", "parent"),
				RouteUID:  "parent-uid",
				RuleIndex: 1,
				RuleName:  "direct",
				Backends: []ir.RouteTableBackend{
					{Ref: ir.RouteTableObjectRef{Kind: "Service", Namespace: "infra", Name: "svc"}, Port: 80, Weight: 1},
					{Ref: ir.RouteTableObjectRef{Kind: "Service", Namespace: "infra", Name: "missing"}, Port: 80, Weight: 2, Error: "not found"},
				},
				Policies: []ir.RouteTablePolicy{{Ref: trafficPolicy, Error: "invalid"}},
				Matches: []ir.RouteTableMatch{{
					MatchIndex: 0,
					Match:      prefixMatch("/direct"),
					Servers: []ir.RouteTableMatchServer{
						{Name: "example", Order: new(2)},
						{Name: "other"},
					},
					Action: ir.RouteTableActionForward,
					Rewrite: &ir.RouteTableRewrite{
						PathType:  ir.RouteTableRewriteReplacePrefixMatch,
						PathValue: "/v1",
						Hostname:  "internal.example.com",
					},
				}},
			},
			{
				Route:     httpRouteRef("a", "child"),
				RouteUID:  "child-uid",
				RuleIndex: 0,
				Chain: []ir.RouteTableHop{
					{Route: httpRouteRef("infra", "parent"), RuleIndex: 0, RuleName: "delegate", MatchIndex: 1},
				},
				Matches: []ir.RouteTableMatch{
					{
						MatchIndex: 0,
						Match:      prefixMatch("/a/1"),
						Servers:    []ir.RouteTableMatchServer{{Name: "example", Order: new(0)}},
						Action:     ir.RouteTableActionShadowed,
						Message:    ir.RouteTableShadowedMessage,
						ShadowedBy: &ir.RouteTableMatchRef{Route: httpRouteRef("b", "earlier"), RuleIndex: 3, MatchIndex: 2},
					},
					{
						MatchIndex: 1,
						Match:      prefixMatch("/a/2"),
						Servers:    []ir.RouteTableMatchServer{{Name: "example"}},
						Action:     ir.RouteTableActionDropped,
						Message:    "no backends",
					},
				},
			},
		},
	}
}

func TestRecords(t *testing.T) {
	records := Records(testTable(), testInstallNamespace)

	// There is one record per route, in the route's namespace.
	require.Len(t, records, 2)
	parent, child := records[0], records[1]
	assert.Equal(t, "infra", parent.Namespace)
	assert.Equal(t, recordName(testInstallNamespace, testGateway, httpRouteRef("infra", "parent")), parent.Name)
	assert.Equal(t, "a", child.Namespace)
	assert.Equal(t, recordName(testInstallNamespace, testGateway, httpRouteRef("a", "child")), child.Name)

	// Each record has the install label and is owned by its route.
	wantLabels := map[string]string{InstallLabel: testInstallNamespace, ManagedByLabel: ManagedByValue}
	assert.Equal(t, wantLabels, parent.Labels)
	assert.Equal(t, wantLabels, child.Labels)
	assert.Equal(t, []metav1.OwnerReference{{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "HTTPRoute",
		Name:       "parent",
		UID:        "parent-uid",
	}}, parent.OwnerReferences)
	assert.Equal(t, []metav1.OwnerReference{{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "HTTPRoute",
		Name:       "child",
		UID:        "child-uid",
	}}, child.OwnerReferences)

	// The parent's record has both servers, its backends, policies and rewrite.
	gatewayReference := kgateway.RouteTableObjectReference{
		Group:     new(gwv1.GroupName),
		Kind:      new("Gateway"),
		Namespace: new("infra"),
		Name:      new("gw"),
	}
	listenerReference := gatewayReference
	listenerReference.SectionName = new("http")
	policyReference := kgateway.RouteTableObjectReference{
		Group:     new("gateway.kgateway.dev"),
		Kind:      new("TrafficPolicy"),
		Namespace: new("infra"),
		Name:      new("tp"),
	}
	exampleServer := kgateway.RouteTableServer{
		Name:     "example",
		Listener: listenerReference,
		Hostname: "example.com",
		Port:     80,
		Protocol: "HTTP",
	}
	assert.Equal(t, kgateway.RouteTableRecordSpec{
		RouteRef:   httpRouteReference("infra", "parent"),
		GatewayRef: gatewayReference,
		Servers: []kgateway.RouteTableServer{
			exampleServer,
			{
				Name:     "other",
				Listener: listenerReference,
				Hostname: "other.example.com",
				Port:     80,
				Protocol: "HTTP",
				Policies: []kgateway.RouteTablePolicy{{Ref: policyReference, Fields: []string{"cors"}}},
				Replaced: new(true),
				Message:  new("invalid virtual host"),
			},
		},
		Rules: []kgateway.RouteTableRule{{
			RuleIndex: 1,
			Name:      new("direct"),
			Paths: []kgateway.RouteTablePath{{
				Backends: []kgateway.RouteTableBackend{
					{
						Ref:    &kgateway.RouteTableObjectReference{Kind: new("Service"), Namespace: new("infra"), Name: new("svc")},
						Port:   new(int32(80)),
						Weight: 1,
					},
					{
						Ref:    &kgateway.RouteTableObjectReference{Kind: new("Service"), Namespace: new("infra"), Name: new("missing")},
						Port:   new(int32(80)),
						Weight: 2,
						Error:  new("not found"),
					},
				},
				Policies: []kgateway.RouteTablePolicy{{Ref: policyReference, Error: new("invalid")}},
				Matches: []kgateway.RouteTableMatch{{
					MatchIndex: 0,
					Match:      prefixHTTPMatch("/direct"),
					Servers: []kgateway.RouteTableMatchServer{
						{Name: "example", Order: new(int32(2))},
						{Name: "other"},
					},
					Action: kgateway.RouteTableAction("Forward"),
					Rewrite: &kgateway.RouteTableRewrite{
						PathType:  new(kgateway.RouteTableRewritePathType("ReplacePrefixMatch")),
						PathValue: new("/v1"),
						Hostname:  new("internal.example.com"),
					},
				}},
			}},
		}},
	}, parent.Spec)

	// The child's record has only the server it is served on, its delegation chain,
	// and the match that shadows its first match.
	assert.Equal(t, kgateway.RouteTableRecordSpec{
		RouteRef:   httpRouteReference("a", "child"),
		GatewayRef: gatewayReference,
		Servers:    []kgateway.RouteTableServer{exampleServer},
		Rules: []kgateway.RouteTableRule{{
			RuleIndex: 0,
			Paths: []kgateway.RouteTablePath{{
				Chain: []kgateway.RouteTableHop{{
					Route:      httpRouteReference("infra", "parent"),
					RuleIndex:  0,
					RuleName:   new("delegate"),
					MatchIndex: 1,
				}},
				Matches: []kgateway.RouteTableMatch{
					{
						MatchIndex: 0,
						Match:      prefixHTTPMatch("/a/1"),
						Servers:    []kgateway.RouteTableMatchServer{{Name: "example", Order: new(int32(0))}},
						Action:     kgateway.RouteTableAction("Shadowed"),
						Message:    new(ir.RouteTableShadowedMessage),
						ShadowedBy: &kgateway.RouteTableMatchReference{
							Route:      httpRouteReference("b", "earlier"),
							RuleIndex:  3,
							MatchIndex: 2,
						},
					},
					{
						MatchIndex: 1,
						Match:      prefixHTTPMatch("/a/2"),
						Servers:    []kgateway.RouteTableMatchServer{{Name: "example"}},
						Action:     kgateway.RouteTableAction("Dropped"),
						Message:    new("no backends"),
					},
				},
			}},
		}},
	}, child.Spec)
}

func TestRecordsGroupsRuleEntries(t *testing.T) {
	// One route has rule 0 reached through two delegation chains, and rule 2.
	entry := func(ruleIndex int, parent string) ir.RouteTableRoute {
		return ir.RouteTableRoute{
			Route:     httpRouteRef("a", "child"),
			RuleIndex: ruleIndex,
			Chain:     []ir.RouteTableHop{{Route: httpRouteRef("infra", parent)}},
			Matches: []ir.RouteTableMatch{{
				Match:   prefixMatch("/"),
				Servers: []ir.RouteTableMatchServer{{Name: "example", Order: new(0)}},
				Action:  ir.RouteTableActionForward,
			}},
		}
	}
	table := ir.GatewayRouteTable{
		Gateway: testGateway,
		Servers: []ir.RouteTableServer{testServer("example", "example.com")},
		Routes:  []ir.RouteTableRoute{entry(0, "parent-1"), entry(2, "parent-1"), entry(0, "parent-2")},
	}

	records := Records(table, testInstallNamespace)

	// The record has one rule per rule index, with one path per chain.
	require.Len(t, records, 1)
	rules := records[0].Spec.Rules
	require.Len(t, rules, 2)
	assert.Equal(t, int32(0), rules[0].RuleIndex)
	require.Len(t, rules[0].Paths, 2)
	assert.Equal(t, httpRouteReference("infra", "parent-1"), rules[0].Paths[0].Chain[0].Route)
	assert.Equal(t, httpRouteReference("infra", "parent-2"), rules[0].Paths[1].Chain[0].Route)
	assert.Equal(t, int32(2), rules[1].RuleIndex)
	require.Len(t, rules[1].Paths, 1)
}

func TestOwnerReferences(t *testing.T) {
	tests := []struct {
		name  string
		route ir.RouteTableObjectRef
		uid   types.UID
		want  []metav1.OwnerReference
	}{
		{
			name:  "HTTPRoute",
			route: httpRouteRef("default", "route"),
			uid:   "uid",
			want:  []metav1.OwnerReference{{APIVersion: "gateway.networking.k8s.io/v1", Kind: "HTTPRoute", Name: "route", UID: "uid"}},
		},
		{
			name:  "GRPCRoute",
			route: ir.RouteTableObjectRef{Group: gwv1.GroupName, Kind: "GRPCRoute", Namespace: "default", Name: "route"},
			uid:   "uid",
			want:  []metav1.OwnerReference{{APIVersion: "gateway.networking.k8s.io/v1", Kind: "GRPCRoute", Name: "route", UID: "uid"}},
		},
		{
			name:  "route with no UID",
			route: httpRouteRef("default", "route"),
			want:  nil,
		},
		{
			name:  "route of another kind",
			route: ir.RouteTableObjectRef{Group: "example.com", Kind: "CustomRoute", Namespace: "default", Name: "route"},
			uid:   "uid",
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ownerReferences(tt.route, tt.uid))
		})
	}
}

func TestRecordName(t *testing.T) {
	route := httpRouteRef("default", "route")
	name := recordName(testInstallNamespace, testGateway, route)

	t.Run("has the route name and a hash", func(t *testing.T) {
		assert.Regexp(t, `^route-[0-9a-f]{16}$`, name)
		assert.Equal(t, name, recordName(testInstallNamespace, testGateway, route))
	})

	t.Run("differs for another install, Gateway or route kind", func(t *testing.T) {
		grpcRoute := route
		grpcRoute.Kind = "GRPCRoute"

		assert.NotEqual(t, name, recordName("other-install", testGateway, route))
		assert.NotEqual(t, name, recordName(testInstallNamespace, types.NamespacedName{Namespace: "infra", Name: "other-gw"}, route))
		assert.NotEqual(t, name, recordName(testInstallNamespace, types.NamespacedName{Namespace: "other", Name: "gw"}, route))
		assert.NotEqual(t, name, recordName(testInstallNamespace, testGateway, grpcRoute))
	})

	t.Run("does not depend on the route namespace", func(t *testing.T) {
		assert.Equal(t, name, recordName(testInstallNamespace, testGateway, httpRouteRef("other", "route")))
	})

	t.Run("a long route name is cut to a valid object name", func(t *testing.T) {
		long := httpRouteRef("default", strings.Repeat("a", 253))
		other := httpRouteRef("default", strings.Repeat("a", 252)+"b")

		got := recordName(testInstallNamespace, testGateway, long)

		assert.Len(t, got, 253)
		assert.Empty(t, validation.IsDNS1123Subdomain(got))
		assert.NotEqual(t, got, recordName(testInstallNamespace, testGateway, other))
	})

	t.Run("a name is not cut at a dot or dash", func(t *testing.T) {
		// The character at the cut is a dot, and the one before it a dash.
		dotted := httpRouteRef("default", strings.Repeat("a", maxRouteNameLength-2)+"-."+strings.Repeat("b", 10))

		got := recordName(testInstallNamespace, testGateway, dotted)

		assert.Regexp(t, `^a+-[0-9a-f]{16}$`, got)
		assert.Empty(t, validation.IsDNS1123Subdomain(got))
	})
}

func TestHTTPMatch(t *testing.T) {
	t.Run("an empty match gets the default path", func(t *testing.T) {
		assert.Equal(t, prefixHTTPMatch("/"), httpMatch(gwv1.HTTPRouteMatch{}))
	})

	t.Run("a path with no type is a prefix", func(t *testing.T) {
		in := gwv1.HTTPRouteMatch{Path: &gwv1.HTTPPathMatch{Value: new("/foo")}}

		assert.Equal(t, prefixHTTPMatch("/foo"), httpMatch(in))
	})

	t.Run("every condition is converted, with the default types written out", func(t *testing.T) {
		in := gwv1.HTTPRouteMatch{
			Path:   &gwv1.HTTPPathMatch{Type: new(gwv1.PathMatchRegularExpression), Value: new("/foo/.*")},
			Method: new(gwv1.HTTPMethodPost),
			Headers: []gwv1.HTTPHeaderMatch{
				{Name: "x-env", Value: "prod"},
				{Type: new(gwv1.HeaderMatchRegularExpression), Name: "x-team", Value: "a|b"},
				{Name: "x-present"},
			},
			QueryParams: []gwv1.HTTPQueryParamMatch{
				{Name: "v", Value: "1"},
				{Type: new(gwv1.QueryParamMatchRegularExpression), Name: "id", Value: "[0-9]+"},
			},
		}

		got := httpMatch(in)

		assert.Equal(t, kgateway.RouteTableHTTPMatch{
			Path:   kgateway.RouteTablePathMatch{Type: "RegularExpression", Value: "/foo/.*"},
			Method: new("POST"),
			Headers: []kgateway.RouteTableValueMatch{
				{Type: "Exact", Name: "x-env", Value: new("prod")},
				{Type: "RegularExpression", Name: "x-team", Value: new("a|b")},
				{Type: "Exact", Name: "x-present"},
			},
			QueryParams: []kgateway.RouteTableValueMatch{
				{Type: "Exact", Name: "v", Value: new("1")},
				{Type: "RegularExpression", Name: "id", Value: new("[0-9]+")},
			},
		}, got)
	})
}
