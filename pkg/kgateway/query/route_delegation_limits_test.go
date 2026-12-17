package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// delegatingHTTPRoute delegates to the named children. It has no parentRefs, so it attaches to
// any parent.
func delegatingHTTPRoute(ns, name string, delegateTo ...string) *gwv1.HTTPRoute {
	r := &gwv1.HTTPRoute{
		TypeMeta:   metav1.TypeMeta{Kind: wellknown.HTTPRouteKind, APIVersion: gwv1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
	}
	var refs []gwv1.HTTPBackendRef
	for _, child := range delegateTo {
		refs = append(refs, gwv1.HTTPBackendRef{
			BackendRef: gwv1.BackendRef{
				BackendObjectReference: gwv1.BackendObjectReference{
					Group: new(gwv1.Group(gwv1.GroupName)),
					Kind:  new(gwv1.Kind(wellknown.HTTPRouteKind)),
					Name:  gwv1.ObjectName(child),
				},
			},
		})
	}
	if len(refs) > 0 {
		r.Spec.Rules = []gwv1.HTTPRouteRule{{BackendRefs: refs}}
	}
	return r
}

// layeredGraph builds levels of width routes where every route delegates to the whole next
// level. It returns the routes and the names of the first level.
func layeredGraph(ns string, levels, width int) ([]client.Object, []string) {
	names := func(lvl int) []string {
		out := make([]string, width)
		for i := range out {
			out[i] = fmt.Sprintf("n-%d-%d", lvl, i)
		}
		return out
	}
	var objs []client.Object
	for lvl := 1; lvl <= levels; lvl++ {
		var next []string
		if lvl < levels {
			next = names(lvl + 1)
		}
		for _, name := range names(lvl) {
			objs = append(objs, delegatingHTTPRoute(ns, name, next...))
		}
	}
	return objs, names(1)
}

func rootIR(ns string, delegateTo []string) *ir.HttpRouteIR {
	backends := make([]ir.HttpBackendOrDelegate, 0, len(delegateTo))
	for _, name := range delegateTo {
		backends = append(backends, ir.HttpBackendOrDelegate{Delegate: &ir.ObjectSource{
			Group: gwv1.GroupName, Kind: wellknown.HTTPRouteKind, Name: name, Namespace: ns,
		}})
	}
	return &ir.HttpRouteIR{
		ObjectSource: ir.ObjectSource{Name: "root", Namespace: ns},
		Rules:        []ir.HttpRouteRuleIR{{Backends: backends}},
	}
}

// walkDelegation returns the number of resolved delegated routes under ri and every error on a
// delegated ref.
func walkDelegation(ri *query.RouteInfo) (int, []error) {
	hr, ok := ri.Object.(*ir.HttpRouteIR)
	if !ok {
		return 0, nil
	}
	count := 0
	var errs []error
	seen := map[ir.ObjectSource]bool{}
	for _, rule := range hr.Rules {
		for _, b := range rule.Backends {
			if b.Delegate == nil || seen[*b.Delegate] {
				continue
			}
			seen[*b.Delegate] = true
			children, err := ri.GetChildrenForRef(*b.Delegate)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, c := range children {
				n, childErrs := walkDelegation(c)
				count += 1 + n
				errs = append(errs, childErrs...)
			}
		}
	}
	return count, errs
}

func countErrors(errs []error, target error) int {
	n := 0
	for _, err := range errs {
		if errors.Is(err, target) {
			n++
		}
	}
	return n
}

func TestGetRouteChainBoundsWideDelegation(t *testing.T) {
	// 4 routes per level over 8 levels stays under the depth cap but needs about 87k expansions.
	objs, first := layeredGraph("default", 8, 4)
	q := newQueries(t, objs...)

	// A regression hangs or runs out of memory instead of failing, so guard with a timeout.
	done := make(chan *query.RouteInfo, 1)
	go func() {
		done <- q.GetRouteChain(krt.TestingDummyContext{}, context.Background(), rootIR("default", first), nil, gwv1.ParentReference{})
	}()
	var routeInfo *query.RouteInfo
	select {
	case routeInfo = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("GetRouteChain did not finish, so delegation resolution is unbounded")
	}
	require.NotNil(t, routeInfo)

	resolved, errs := walkDelegation(routeInfo)
	assert.LessOrEqual(t, resolved, query.MaxDelegationExpansions, "resolved routes must stay within the expansion limit")
	assert.Positive(t, countErrors(errs, query.ErrDelegationBudgetExceeded), "refs past the limit must report it")
	assert.Zero(t, countErrors(errs, query.ErrUnresolvedReference), "refs past the limit must not look unresolved")
}

func TestGetRouteChainCapsDelegationDepth(t *testing.T) {
	const chainLen = 15
	var objs []client.Object
	for i := 1; i <= chainLen; i++ {
		var next []string
		if i < chainLen {
			next = []string{fmt.Sprintf("r-%d", i+1)}
		}
		objs = append(objs, delegatingHTTPRoute("default", fmt.Sprintf("r-%d", i), next...))
	}
	q := newQueries(t, objs...)

	routeInfo := q.GetRouteChain(krt.TestingDummyContext{}, context.Background(), rootIR("default", []string{"r-1"}), nil, gwv1.ParentReference{})
	require.NotNil(t, routeInfo)

	resolved, errs := walkDelegation(routeInfo)
	assert.Equal(t, 10, resolved, "the chain must stop at the maximum depth")
	assert.Equal(t, 1, countErrors(errs, query.ErrDelegationDepthExceeded), "the route at the depth cap must report it")
}

func TestDelegationExpansionLimitAccounting(t *testing.T) {
	// The wildcard selects 3 leaf routes, then the root names a route that doesn't exist.
	objs := []client.Object{
		delegatingHTTPRoute("budget", "a"),
		delegatingHTTPRoute("budget", "b"),
		delegatingHTTPRoute("budget", "c"),
	}
	root := rootIR("budget", []string{"*", "missing"})
	refErr := func(t *testing.T, ri *query.RouteInfo, name string) error {
		t.Helper()
		_, err := ri.GetChildrenForRef(ir.ObjectSource{Group: gwv1.GroupName, Kind: wellknown.HTTPRouteKind, Namespace: "budget", Name: name})
		return err
	}

	tests := []struct {
		name            string
		limit           int
		wantRefused     int
		wantWildcardErr error
		wantMissingErr  error
	}{
		{
			name:           "a limit equal to the routes resolves them all",
			limit:          3,
			wantMissingErr: query.ErrUnresolvedReference,
		},
		{
			// A single refusal is enough to stop looking up the remaining refs.
			name:            "one refusal refuses the remaining refs",
			limit:           2,
			wantRefused:     2,
			wantWildcardErr: query.ErrDelegationBudgetExceeded,
			wantMissingErr:  query.ErrDelegationBudgetExceeded,
		},
		{
			// The wildcard resolves 1 route and refuses 2, then the missing ref is refused
			// without a lookup.
			name:            "a smaller limit refuses the rest",
			limit:           1,
			wantRefused:     3,
			wantWildcardErr: query.ErrDelegationBudgetExceeded,
			wantMissingErr:  query.ErrDelegationBudgetExceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := newQueries(t, objs...)
			routeInfo, refused := query.GetRouteChainWithExpansionLimit(q, krt.TestingDummyContext{}, root, tt.limit)
			require.NotNil(t, routeInfo)
			assert.Equal(t, tt.wantRefused, refused)
			if tt.wantWildcardErr == nil {
				assert.NoError(t, refErr(t, routeInfo, "*"))
			} else {
				assert.ErrorIs(t, refErr(t, routeInfo, "*"), tt.wantWildcardErr)
			}
			assert.ErrorIs(t, refErr(t, routeInfo, "missing"), tt.wantMissingErr)
		})
	}
}

func TestGetRoutesForGatewaySharesDelegationBudget(t *testing.T) {
	// 3 routes per level over 8 levels needs 9840 expansions, just under the limit. Two root
	// routes on the same Gateway need twice that, so only a shared budget refuses any.
	graph, first := layeredGraph("default", 8, 3)
	root := func(name string) *gwv1.HTTPRoute {
		r := delegatingHTTPRoute("default", name, first...)
		r.Spec.ParentRefs = []gwv1.ParentReference{{Name: "test"}}
		return r
	}
	gateway := gw()
	gateway.Spec.Listeners = []gwv1.Listener{{Name: "http", Protocol: gwv1.HTTPProtocolType}}

	tests := []struct {
		name        string
		roots       []client.Object
		wantRefused bool
	}{
		{name: "one root fits the limit", roots: []client.Object{root("root-a")}},
		{name: "two roots share the limit", roots: []client.Object{root("root-a"), root("root-b")}, wantRefused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := newQueries(t, append(tt.roots, graph...)...)
			routes, err := q.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gateway})
			require.NoError(t, err)
			require.Len(t, routes.GetListenerResult(gateway, "http").Routes, len(tt.roots))
			if tt.wantRefused {
				assert.Positive(t, routes.DelegationExpansionsRefused, "the second root must draw on the same budget")
			} else {
				assert.Zero(t, routes.DelegationExpansionsRefused, "a single root under the limit must resolve fully")
			}
		})
	}
}
