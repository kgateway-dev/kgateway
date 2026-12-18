package query

import (
	"istio.io/istio/pkg/kube/krt"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// GetRouteChainWithExpansionLimit resolves route with a budget of limit expansions and returns
// the number of expansions it refused.
func GetRouteChainWithExpansionLimit(q GatewayQueries, kctx krt.HandlerContext, route ir.Route, limit int) (*RouteInfo, int) {
	budget := &delegationBudget{remaining: limit}
	routeInfo := q.(*gatewayQueries).getRouteChain(kctx, route, nil, gwv1.ParentReference{}, budget)
	return routeInfo, budget.refused
}
