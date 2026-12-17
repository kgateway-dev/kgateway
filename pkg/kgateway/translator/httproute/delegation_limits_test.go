package httproute_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/httproute"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestDelegationLimitErrors(t *testing.T) {
	tests := []struct {
		name             string
		limitErr         error
		wantResolvedRefs metav1.ConditionStatus
		wantReason       gwv1.RouteConditionReason
	}{
		{
			// The expansion limit covers the whole Gateway, so the gateway translator logs and
			// counts it instead of writing status on whichever route reached it.
			name:             "expansion limit stays off route status",
			limitErr:         query.ErrDelegationBudgetExceeded,
			wantResolvedRefs: metav1.ConditionTrue,
			wantReason:       gwv1.RouteReasonResolvedRefs,
		},
		{
			name:             "depth cap is reported on the route",
			limitErr:         query.ErrDelegationDepthExceeded,
			wantResolvedRefs: metav1.ConditionFalse,
			wantReason:       gwv1.RouteReasonRefNotPermitted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newGatewayHTTPRouteTranslatorFixture(t)
			delegate := ir.ObjectSource{Group: gwv1.GroupName, Kind: wellknown.HTTPRouteKind, Namespace: "bar", Name: "child"}
			f.routeir.Rules = []ir.HttpRouteRuleIR{{
				Matches:  []gwv1.HTTPRouteMatch{{Path: &gwv1.HTTPPathMatch{Type: new(gwv1.PathMatchPathPrefix), Value: new("/team")}}},
				Backends: []ir.HttpBackendOrDelegate{{Delegate: &delegate}},
			}}
			children := query.NewBackendMap[[]*query.RouteInfo]()
			children.AddError(delegate, fmt.Errorf("ignoring child route bar/child for parent bar/foo-httproute: %w", tt.limitErr))
			f.routeInfo = &query.RouteInfo{Object: f.routeir, Children: children}

			routes := httproute.TranslateGatewayHTTPRouteRules(f.ctx, f.routeInfo, f.parentRefReporter, f.baseReporter)

			require.Len(t, routes, 1)
			assert.ErrorIs(t, routes[0].RouteReplacementError, tt.limitErr, "the delegating rule must fail closed")

			routeStatus := f.reportsMap.BuildRouteStatus(f.route, wellknown.DefaultGatewayClassName)
			require.NotNil(t, routeStatus)
			require.Len(t, routeStatus.Parents, 1)
			resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
			require.NotNil(t, resolvedRefs)
			assert.Equal(t, tt.wantResolvedRefs, resolvedRefs.Status)
			assert.Equal(t, string(tt.wantReason), resolvedRefs.Reason)
		})
	}
}
