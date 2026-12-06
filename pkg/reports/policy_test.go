package reports

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

func TestPolicyStatusReport(t *testing.T) {
	tests := []struct {
		name            string
		fakeTranslation func(a *assert.Assertions, reporter reporter.Reporter)
		key             reporter.PolicyKey
		currentStatus   gwv1.PolicyStatus
		controller      string
		wantStatus      *gwv1.PolicyStatus
	}{
		{
			name: "empty status on current object and no status updates during translation",
			fakeTranslation: func(a *assert.Assertions, statusReporter reporter.Reporter) {
				policyReport := statusReporter.Policy(reporter.PolicyKey{
					Group:     "example.com",
					Kind:      "Policy",
					Namespace: "default",
					Name:      "example",
				}, 1)
				a.NotNil(policyReport)
				// during gw-1 translation, reporter will default to positive conditions
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-1"),
				})
				// during gw-2 translation, reporter will default to positive conditions
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-2"),
				})
			},
			key: reporter.PolicyKey{
				Group:     "example.com",
				Kind:      "Policy",
				Namespace: "default",
				Name:      "example",
			},
			controller: "example-controller",
			wantStatus: &gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-1"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-2"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
				},
			},
		},
		{
			name: "status on existing object and status updates during translation",
			fakeTranslation: func(a *assert.Assertions, statusReporter reporter.Reporter) {
				policyReport := statusReporter.Policy(reporter.PolicyKey{
					Group:     "example.com",
					Kind:      "Policy",
					Namespace: "default",
					Name:      "example",
				}, 2)
				a.NotNil(policyReport)
				// during gw-1 translation, add PolicyReasonValid
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-1"),
				}).SetCondition(reporter.PolicyCondition{
					Type:   string(shared.PolicyConditionAccepted),
					Status: metav1.ConditionTrue,
					Reason: string(shared.PolicyReasonValid),
				})
				// during gw-1 translation, add PolicyReasonAttached
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-1"),
				}).SetAttachmentState(reporter.PolicyAttachmentStateAttached)
				// during gw-2 translation, add PolicyReasonInvalid
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-2"),
				}).SetCondition(reporter.PolicyCondition{
					Type:   string(shared.PolicyConditionAccepted),
					Status: metav1.ConditionFalse,
					Reason: string(shared.PolicyReasonInvalid),
				})
			},
			key: reporter.PolicyKey{
				Group:     "example.com",
				Kind:      "Policy",
				Namespace: "default",
				Name:      "example",
			},
			controller: "example-controller",
			currentStatus: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					// No existing status for gw-1 but test with an existing status for gw-2
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-2"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionTrue,
								Reason:             string(shared.PolicyReasonValid),
							},
						},
					},
				},
			},
			wantStatus: &gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-1"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionTrue,
								Reason:             string(shared.PolicyReasonValid),
							},
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionTrue,
								Reason:             string(shared.PolicyReasonAttached),
								Message:            reporter.PolicyAttachedMsg,
							},
						},
					},
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-2"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonInvalid),
							},
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
				},
			},
		},
		{
			name: "status on existing object and report map with empty policy entry during translation",
			fakeTranslation: func(a *assert.Assertions, statusReporter reporter.Reporter) {
				// Policy is added to report map but no ancestor refs are added
				policyReport := statusReporter.Policy(reporter.PolicyKey{
					Group:     "example.com",
					Kind:      "Policy",
					Namespace: "default",
					Name:      "example",
				}, 2)
				a.NotNil(policyReport)
			},
			key: reporter.PolicyKey{
				Group:     "example.com",
				Kind:      "Policy",
				Namespace: "default",
				Name:      "example",
			},
			controller: "example-controller",
			currentStatus: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					// Existing stale status for gw-1 that should be cleared
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-1"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionTrue,
								Reason:             string(shared.PolicyReasonValid),
							},
						},
					},
				},
			},
			wantStatus: &gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{},
			},
		},
		{
			// Foreign ancestors present in currentStatus are excluded from the desired
			// status: statussync.MergePolicyAncestorStatuses re-adds them at write time from
			// its own authoritative read. currentStatus is still consulted here for
			// LastTransitionTime and observedGeneration continuity on the ancestors we own.
			name: "exclude ancestor status belonging to external controllers",
			fakeTranslation: func(a *assert.Assertions, statusReporter reporter.Reporter) {
				policyReport := statusReporter.Policy(reporter.PolicyKey{
					Group:     "example.com",
					Kind:      "Policy",
					Namespace: "default",
					Name:      "example",
				}, 2)
				a.NotNil(policyReport)
				// during gw-1 translation, add PolicyReasonValid
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-1"),
				}).SetCondition(reporter.PolicyCondition{
					Type:   string(shared.PolicyConditionAccepted),
					Status: metav1.ConditionTrue,
					Reason: string(shared.PolicyReasonValid),
				})
				// during gw-2 translation, add PolicyReasonInvalid
				policyReport.AncestorRef(gwv1.ParentReference{
					Group:     new(gwv1.Group("gateway.networking.k8s.io")),
					Kind:      new(gwv1.Kind("Gateway")),
					Namespace: new(gwv1.Namespace("default")),
					Name:      gwv1.ObjectName("gw-2"),
				}).SetCondition(reporter.PolicyCondition{
					Type:   string(shared.PolicyConditionAccepted),
					Status: metav1.ConditionFalse,
					Reason: string(shared.PolicyReasonInvalid),
				})
			},
			key: reporter.PolicyKey{
				Group:     "example.com",
				Kind:      "Policy",
				Namespace: "default",
				Name:      "example",
			},
			controller: "example-controller",
			currentStatus: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-3"),
						},
						ControllerName: "not-our-controller", // not our controller
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               "ExternalType",
								Status:             metav1.ConditionFalse,
								Reason:             "ExternalReason",
							},
						},
					},
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-1"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonInvalid),
							},
						},
					},
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-2"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 1,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
				},
			},
			wantStatus: &gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-1"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionTrue,
								Reason:             string(shared.PolicyReasonValid),
							},
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
					{
						AncestorRef: gwv1.ParentReference{
							Group:     new(gwv1.Group("gateway.networking.k8s.io")),
							Kind:      new(gwv1.Kind("Gateway")),
							Namespace: new(gwv1.Namespace("default")),
							Name:      gwv1.ObjectName("gw-2"),
						},
						ControllerName: "example-controller",
						Conditions: []metav1.Condition{
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAccepted),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonInvalid),
							},
							{
								ObservedGeneration: 2,
								Type:               string(shared.PolicyConditionAttached),
								Status:             metav1.ConditionFalse,
								Reason:             string(shared.PolicyReasonPending),
							},
						},
					},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := assert.New(t)

			rm := NewReportMap()
			reporter := NewReporter(&rm)
			if tc.fakeTranslation != nil {
				tc.fakeTranslation(a, reporter)
			}

			gotStatus := rm.BuildPolicyStatus(tc.key, tc.controller, tc.currentStatus)
			diff := cmp.Diff(tc.wantStatus, gotStatus, cmpopts.IgnoreFields(metav1.Condition{}, "LastTransitionTime"))
			a.Empty(diff)
		})
	}
}

// The Gateway API cap lives in statussync.MergePolicyAncestorStatuses, which is the only
// layer with an authoritative read of the live ancestors it has to cap alongside ours.
// The builder publishes every ancestor it translated, uncapped, so the merge decides which
// entries survive with the whole list in hand.
func TestBuildPolicyStatusPublishesEveryTranslatedAncestorUncapped(t *testing.T) {
	rm := NewReportMap()
	statusReporter := NewReporter(&rm)
	key := reporter.PolicyKey{
		Group:     "example.com",
		Kind:      "Policy",
		Namespace: "default",
		Name:      "example",
	}

	const ancestors = MaxPolicyStatusAncestors + 1
	policyReporter := statusReporter.Policy(key, 1)
	for i := range ancestors {
		policyReporter.AncestorRef(gwv1.ParentReference{
			Group:     new(gwv1.Group("gateway.networking.k8s.io")),
			Kind:      new(gwv1.Kind("Gateway")),
			Namespace: new(gwv1.Namespace("default")),
			Name:      gwv1.ObjectName(fmt.Sprintf("gw-%02d", i)),
		}).SetCondition(reporter.PolicyCondition{
			Type:   string(shared.PolicyConditionAccepted),
			Status: metav1.ConditionTrue,
			Reason: string(shared.PolicyReasonValid),
		})
	}

	gotStatus := rm.BuildPolicyStatus(key, "example-controller", gwv1.PolicyStatus{})
	require.NotNil(t, gotStatus)
	require.Len(t, gotStatus.Ancestors, ancestors)
}

// The builder publishes only the ancestors we own. Foreign ancestors are re-derived by the
// merge from its own read of the live object, so preserving them here would only produce
// entries the merge discards.
func TestBuildPolicyStatusExcludesForeignAncestors(t *testing.T) {
	rm := NewReportMap()
	statusReporter := NewReporter(&rm)
	key := reporter.PolicyKey{
		Group:     "example.com",
		Kind:      "Policy",
		Namespace: "default",
		Name:      "example",
	}
	statusReporter.Policy(key, 1).AncestorRef(gwv1.ParentReference{Name: "our-gw"}).
		SetCondition(reporter.PolicyCondition{
			Type:   string(shared.PolicyConditionAccepted),
			Status: metav1.ConditionTrue,
			Reason: string(shared.PolicyReasonValid),
		})

	currentStatus := gwv1.PolicyStatus{Ancestors: []gwv1.PolicyAncestorStatus{{
		AncestorRef:    gwv1.ParentReference{Name: "their-gw"},
		ControllerName: "other.example/controller",
	}}}

	gotStatus := rm.BuildPolicyStatus(key, "example-controller", currentStatus)

	require.NotNil(t, gotStatus)
	require.Len(t, gotStatus.Ancestors, 1)
	require.Equal(t, gwv1.GatewayController("example-controller"), gotStatus.Ancestors[0].ControllerName)
}

func TestAddAttachmentConditionSharedPort(t *testing.T) {
	tests := []struct {
		name        string
		state       reporter.PolicyAttachmentState
		wantStatus  metav1.ConditionStatus
		wantReason  shared.PolicyConditionReason
		wantMessage string
	}{
		{
			name:        "attached",
			state:       reporter.PolicyAttachmentStateAttached | reporter.PolicyAttachmentStateSharedPort,
			wantStatus:  metav1.ConditionTrue,
			wantReason:  shared.PolicyReasonAttached,
			wantMessage: reporter.PolicyAttachedMsg + ". " + reporter.PolicySharedPortMsg,
		},
		{
			name:        "merged",
			state:       reporter.PolicyAttachmentStateMerged | reporter.PolicyAttachmentStateSharedPort,
			wantStatus:  metav1.ConditionTrue,
			wantReason:  shared.PolicyReasonMerged,
			wantMessage: reporter.PolicyMergedMsg + ". " + reporter.PolicySharedPortMsg,
		},
		{
			name:        "overridden",
			state:       reporter.PolicyAttachmentStateOverridden | reporter.PolicyAttachmentStateSharedPort,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  shared.PolicyReasonOverridden,
			wantMessage: reporter.PolicyOverriddenMsg,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conditions := addAttachmentCondition(nil, tt.state)
			require.Len(t, conditions, 1)
			assert.Equal(t, string(shared.PolicyConditionAttached), conditions[0].Type)
			assert.Equal(t, tt.wantStatus, conditions[0].Status)
			assert.Equal(t, string(tt.wantReason), conditions[0].Reason)
			assert.Equal(t, tt.wantMessage, conditions[0].Message)
		})
	}

	t.Run("not an attachment on its own", func(t *testing.T) {
		assert.Empty(t, addAttachmentCondition(nil, reporter.PolicyAttachmentStateSharedPort),
			"a policy only marked as applying to a shared port must keep its pending Attached condition")
	})
}

func TestSetConditionKeepsPartiallyValid(t *testing.T) {
	accepted := func(reason shared.PolicyConditionReason, status metav1.ConditionStatus, message string) reporter.PolicyCondition {
		return reporter.PolicyCondition{
			Type:    string(shared.PolicyConditionAccepted),
			Status:  status,
			Reason:  string(reason),
			Message: message,
		}
	}
	valid := accepted(shared.PolicyReasonValid, metav1.ConditionTrue, reporter.PolicyAcceptedMsg)
	partiallyValid := accepted(shared.PolicyReasonPartiallyValid, metav1.ConditionTrue, "some settings have no effect")
	invalid := accepted(shared.PolicyReasonInvalid, metav1.ConditionFalse, "broken")

	tests := []struct {
		name       string
		conditions []reporter.PolicyCondition
		wantReason shared.PolicyConditionReason
	}{
		{"valid after partially valid", []reporter.PolicyCondition{partiallyValid, valid}, shared.PolicyReasonPartiallyValid},
		{"partially valid after valid", []reporter.PolicyCondition{valid, partiallyValid}, shared.PolicyReasonPartiallyValid},
		{"invalid after partially valid", []reporter.PolicyCondition{partiallyValid, invalid}, shared.PolicyReasonInvalid},
		{"valid after invalid", []reporter.PolicyCondition{invalid, valid}, shared.PolicyReasonValid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := &AncestorRefReport{}
			for _, c := range tt.conditions {
				report.SetCondition(c)
			}
			require.Len(t, report.Conditions, 1)
			assert.Equal(t, string(tt.wantReason), report.Conditions[0].Reason)
		})
	}
}
