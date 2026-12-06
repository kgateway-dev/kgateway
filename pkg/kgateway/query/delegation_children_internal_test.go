package query

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// TestDelegationBudgetExhaustionMarksEveryRemainingRef checks that an exhausted
// delegation budget still records ErrDelegationBudgetExceeded for every delegate
// ref it refused to expand, instead of leaving them unresolved.
func TestDelegationBudgetExhaustionMarksEveryRemainingRef(t *testing.T) {
	const numRefs = 5
	const limit = 2

	parent := &ir.HttpRouteIR{
		ObjectSource: ir.ObjectSource{Name: "parent", Namespace: "default"},
	}
	var rule ir.HttpRouteRuleIR
	var delegateRefs []ir.ObjectSource
	var objs []client.Object
	for i := 0; i < numRefs; i++ {
		name := fmt.Sprintf("child-%d", i)
		ref := ir.ObjectSource{Group: gwv1.GroupName, Kind: wellknown.HTTPRouteKind, Name: name, Namespace: "default"}
		rule.Backends = append(rule.Backends, ir.HttpBackendOrDelegate{Delegate: &ref})
		delegateRefs = append(delegateRefs, ref)
		objs = append(objs, &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}})
	}
	parent.Rules = []ir.HttpRouteRuleIR{rule}

	q := newDelegationTestQueries(t, objs...)
	info := q.getRouteChain(
		krt.TestingDummyContext{}, context.Background(), parent, nil, gwv1.ParentReference{},
		newDelegationBudgetWithLimit(limit),
	)

	for i, ref := range delegateRefs {
		_, err := info.GetChildrenForRef(ref)
		if i < limit {
			if err != nil {
				t.Fatalf("delegate %s: unexpected error %v", ref.Name, err)
			}
			continue
		}
		if !errors.Is(err, ErrDelegationBudgetExceeded) {
			t.Fatalf("delegate %s: err = %v, want %v", ref.Name, err, ErrDelegationBudgetExceeded)
		}
	}
}

// newDelegationTestQueries builds just enough of the route collections to resolve
// HTTPRoute delegation.
func newDelegationTestQueries(t *testing.T, objs ...client.Object) *gatewayQueries {
	t.Helper()
	anys := make([]any, 0, len(objs))
	for _, obj := range objs {
		anys = append(anys, obj)
	}
	mock := krttest.NewMock(t, anys)
	refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
	policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})
	upstreams := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	routes := krtcollections.NewRoutesIndex(
		krtutil.KrtOptions{},
		krttest.GetMockCollection[*gwv1.HTTPRoute](mock),
		krttest.GetMockCollection[*gwv1.GRPCRoute](mock),
		krttest.GetMockCollection[*gwv1a2.TCPRoute](mock),
		krttest.GetMockCollection[*gwv1a2.TLSRoute](mock),
		policies, upstreams, refgrants, apisettings.Settings{},
	)
	for !routes.HasSynced() || !upstreams.HasSynced() {
		time.Sleep(10 * time.Millisecond)
	}
	return &gatewayQueries{collections: &collections.CommonCollections{Routes: routes}}
}
