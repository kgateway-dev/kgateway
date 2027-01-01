package reports_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

func TestStatusReadsOnlyOurEntryForSharedParent(t *testing.T) {
	const ours, theirs = "kgateway.dev/kgateway", "other.example/controller"
	parent := gwv1.ParentReference{
		Group: new(gwv1.Group(gwv1.GroupName)),
		Kind:  new(gwv1.Kind("Gateway")),
		Name:  "gw",
	}
	ourTime := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	theirTime := metav1.NewTime(ourTime.Add(-time.Hour))

	theirConditions := []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionFalse, Reason: "Pending", LastTransitionTime: theirTime},
		{Type: "other.example/Synced", Status: metav1.ConditionTrue, Reason: "Synced", LastTransitionTime: theirTime},
	}
	ourConditions := []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted", LastTransitionTime: ourTime},
	}

	check := func(t *testing.T, got []metav1.Condition) {
		t.Helper()
		accepted := meta.FindStatusCondition(got, "Accepted")
		require.NotNil(t, accepted)
		require.Equal(t, ourTime, accepted.LastTransitionTime)
		require.Nil(t, meta.FindStatusCondition(got, "other.example/Synced"))
	}

	t.Run("route", func(t *testing.T) {
		route := &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "route", Namespace: "default"}}
		route.Spec.ParentRefs = []gwv1.ParentReference{parent}
		route.Status.Parents = []gwv1.RouteParentStatus{
			{ParentRef: parent, ControllerName: theirs, Conditions: theirConditions},
			{ParentRef: parent, ControllerName: ours, Conditions: ourConditions},
		}
		rm := reports.NewReportMap()
		reports.NewReporter(&rm).Route(route).ParentRef(&parent)

		status := rm.BuildRouteStatus(route, ours)
		require.Len(t, status.Parents, 1)
		check(t, status.Parents[0].Conditions)
	})

	t.Run("policy", func(t *testing.T) {
		key := reporter.PolicyKey{Group: "example.com", Kind: "Policy", Namespace: "default", Name: "policy"}
		rm := reports.NewReportMap()
		reports.NewReporter(&rm).Policy(key, 1).AncestorRef(parent).SetCondition(reporter.PolicyCondition{
			Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted",
		})

		status := rm.BuildPolicyStatus(key, ours, gwv1.PolicyStatus{Ancestors: []gwv1.PolicyAncestorStatus{
			{AncestorRef: parent, ControllerName: theirs, Conditions: theirConditions},
			{AncestorRef: parent, ControllerName: ours, Conditions: ourConditions},
		}})
		require.Len(t, status.Ancestors, 1)
		check(t, status.Ancestors[0].Conditions)
	})
}
