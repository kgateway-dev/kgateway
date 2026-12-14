package routeutils

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func defaultMatcher() gwv1.HTTPRouteMatch {
	t := gwv1.PathMatchPathPrefix
	v := "/"
	return gwv1.HTTPRouteMatch{
		Path: &gwv1.HTTPPathMatch{
			Type:  &t,
			Value: &v,
		},
	}
}

func prefixMatch(s string) *gwv1.HTTPPathMatch {
	t := gwv1.PathMatchPathPrefix
	return &gwv1.HTTPPathMatch{
		Type:  &t,
		Value: &s,
	}
}

func prefixMatcher(s string) gwv1.HTTPRouteMatch {
	return gwv1.HTTPRouteMatch{
		Path: prefixMatch(s),
	}
}

func exactMatcher() gwv1.HTTPRouteMatch {
	t := gwv1.PathMatchExact
	s := "/exact"
	return gwv1.HTTPRouteMatch{
		Path: &gwv1.HTTPPathMatch{
			Type:  &t,
			Value: &s,
		},
	}
}

func regexMatcher(s string) gwv1.HTTPRouteMatch {
	t := gwv1.PathMatchRegularExpression
	return gwv1.HTTPRouteMatch{
		Path: &gwv1.HTTPPathMatch{
			Type:  &t,
			Value: &s,
		},
	}
}

func defaultRt() *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name: "a-test",
		},
	}
}

func defaultRtB() *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name: "b-test",
		},
	}
}

func TestSortableRouteCompareTo(t *testing.T) {
	tests := []struct {
		name       string
		first      *SortableRoute
		second     *SortableRoute
		shouldSwap bool
	}{
		{
			name: "equal will not swap",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: defaultMatcher(),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: defaultMatcher(),
				},
			},
			shouldSwap: false,
		},
		{
			name: "Exact paths will take precedence over prefix",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: prefixMatcher("/exact"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: exactMatcher(),
				},
			},
			shouldSwap: true,
		},
		{
			name: "Exact paths will take precedence over Regex",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/exact"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: exactMatcher(),
				},
			},
			shouldSwap: true,
		},
		{
			name: "Regex paths will take precedence over Prefix",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/regex.*"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: prefixMatcher("/prefix"),
				},
			},
			shouldSwap: false,
		},
		{
			name: "Regex paths will not take precedence over Regex regardless of their lengths",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/regex.*"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/re.*"),
				},
			},
			shouldSwap: false,
		},
		{
			name: "Regex paths will not take precedence over Regex regardless of their lengths",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/re.*"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/regex.*"),
				},
			},
			shouldSwap: false,
		},
		{
			name: "PrefixPaths check length",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: prefixMatcher("/exact"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: prefixMatcher("/exact/2"),
				},
			},
			shouldSwap: true,
		},
		{
			name: "matching paths will check method",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: defaultMatcher(),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path:   prefixMatch("/"),
						Method: new(gwv1.HTTPMethod("GET")),
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "matching paths and method will check headers",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: defaultMatcher(),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello",
						}},
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "different name same ns",
			first: &SortableRoute{
				RouteObject: defaultRtB(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello",
						}},
					},
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test2"),
							Value: "hello",
						}},
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "one has more headers",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello",
						}},
					},
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test2"),
							Value: "hello",
						}, {
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello",
						}},
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "one is higher more headers",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Idx:         1,
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello",
						}},
					},
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Idx:         0,
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						Headers: []gwv1.HTTPHeaderMatch{{
							Name:  gwv1.HTTPHeaderName("test"),
							Value: "hello2",
						}},
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "All else fails use query",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: defaultMatcher(),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: gwv1.HTTPRouteMatch{
						Path: prefixMatch("/"),
						QueryParams: []gwv1.HTTPQueryParamMatch{
							{
								Type:  new(gwv1.QueryParamMatchExact),
								Name:  "test",
								Value: "hello",
							},
						},
					},
				},
			},
			shouldSwap: true,
		},
		{
			name: "Higher PrecedenceWeights will always take precedence: preserve order",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					PrecedenceWeight: 1,
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					PrecedenceWeight: -1,
				},
			},
			shouldSwap: false,
		},
		{
			name: "Higher PrecedenceWeights will always take precedence: swap",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					PrecedenceWeight: -1,
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					PrecedenceWeight: 1,
				},
			},
			shouldSwap: true,
		},
		{
			name: "Same PrecedenceWeights will defer to Gateway API precedence rules (prefer exact over regex)",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: regexMatcher("/exact"),
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match: exactMatcher(),
				},
			},
			shouldSwap: true,
		},
		{
			name: "Higher PrecedenceWeight will override Gateway API precedence rules (use regex over exact)",
			first: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match:            regexMatcher("/exact"),
					PrecedenceWeight: 1,
				},
			},
			second: &SortableRoute{
				RouteObject: defaultRt(),
				Route: ir.HttpRouteRuleMatchIR{
					Match:            exactMatcher(),
					PrecedenceWeight: 0,
				},
			},
			shouldSwap: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			first, second, shouldSwap := tt.first, tt.second, tt.shouldSwap
			// CompareTo is the canonical comparator used by the production sort path
			// (slices.SortStableFunc). A positive result means first sorts after second
			// (the pair would be swapped relative to input order); a non-positive result
			// means first sorts before or equal to second.
			if shouldSwap {
				g.Expect(first.CompareTo(second)).To(BeNumerically(">", 0), "failed swap=%t", shouldSwap)
			} else {
				g.Expect(first.CompareTo(second)).To(BeNumerically("<=", 0), "failed swap=%t", shouldSwap)
			}
		})
	}
}
