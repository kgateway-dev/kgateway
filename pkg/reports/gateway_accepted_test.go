package reports

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

var acceptedGWNN = types.NamespacedName{Namespace: "default", Name: "gw"}

// deployerVerdict is what the Gateway deployer published for the Gateway, if anything.
type deployerVerdict struct {
	generation int64
	err        error
	conds      DeployerConditions
	// earlier is a verdict the deployer published before this one, if any.
	earlier *deployerVerdict
}

// reduceGateway reduces the translation report and the deployer's verdict for the Gateway the
// way the status syncer does: as two contributions to the same target.
func reduceGateway(t *testing.T, gw *gwv1.Gateway, noValidListeners bool, verdict *deployerVerdict) *GatewayReport {
	t.Helper()
	rm := NewReportMap()
	gwReporter := NewReporter(&rm).Gateway(gw)
	gwReporter.Listener(&gw.Spec.Listeners[0]).SetCondition(reporter.ListenerCondition{
		Type:    gwv1.ListenerConditionProgrammed,
		Status:  metav1.ConditionFalse,
		Reason:  gwv1.ListenerReasonInvalid,
		Message: "reserved port",
	})
	if noValidListeners {
		gwReporter.SetCondition(reporter.GatewayCondition{
			Type:    gwv1.GatewayConditionAccepted,
			Status:  metav1.ConditionFalse,
			Reason:  gwv1.GatewayReasonListenersNotValid,
			Message: "No valid listeners",
		})
	}
	contributions := StatusContributionsFromReportMap(StatusSource{Kind: GatewayStatusSource, Name: "default/gw"}, rm)
	if verdict != nil {
		params := NewGatewayParametersStatus()
		if earlier := verdict.earlier; earlier != nil {
			params.Set(acceptedGWNN, earlier.generation, earlier.err, earlier.conds)
		}
		params.Set(acceptedGWNN, verdict.generation, verdict.err, verdict.conds)
		contributions = append(contributions, params.Contributions().List()...)
	}
	return ReduceStatusContributions(contributions).Gateway
}

func acceptedCondition(generation int64, status metav1.ConditionStatus, reason gwv1.GatewayConditionReason, message string) metav1.Condition {
	return metav1.Condition{
		Type:               string(gwv1.GatewayConditionAccepted),
		Status:             status,
		Reason:             string(reason),
		Message:            message,
		ObservedGeneration: generation,
	}
}

// The status writer is the only writer of the Gateway Accepted condition; the deployer's
// verdict on the parameters is one of its inputs.
func TestBuildGWStatusAcceptedWithDeployerVerdict(t *testing.T) {
	invalidParams := errors.New("invalid parametersRef")
	listenersNotValid := "Some listeners are not programmed: http: reserved port"
	tests := []struct {
		name             string
		generation       int64
		live             *metav1.Condition
		noValidListeners bool
		verdict          *deployerVerdict
		want             metav1.Condition
	}{
		{
			name:       "a failed verdict wins over an unprogrammed listener",
			generation: 1,
			verdict:    &deployerVerdict{generation: 1, err: invalidParams},
			want:       acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error()),
		},
		{
			name:             "a failed verdict wins over the report's own Accepted",
			generation:       1,
			noValidListeners: true,
			verdict:          &deployerVerdict{generation: 1, err: invalidParams},
			want:             acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error()),
		},
		{
			name:       "a successful verdict clears InvalidParameters for ListenersNotValid",
			generation: 1,
			live:       new(acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error())),
			verdict:    &deployerVerdict{generation: 1},
			want:       acceptedCondition(1, metav1.ConditionTrue, gwv1.GatewayReasonListenersNotValid, listenersNotValid),
		},
		{
			name:       "before the deployer's first pass, InvalidParameters is kept",
			generation: 1,
			live:       new(acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error())),
			want:       acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error()),
		},
		{
			name:       "a verdict on an older generation does not clear InvalidParameters",
			generation: 2,
			live:       new(acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error())),
			verdict:    &deployerVerdict{generation: 1},
			want:       acceptedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error()),
		},
		{
			name:       "a failed verdict on an older generation is not reported against a newer one",
			generation: 2,
			live:       new(acceptedCondition(1, metav1.ConditionTrue, gwv1.GatewayReasonListenersNotValid, listenersNotValid)),
			verdict:    &deployerVerdict{generation: 1, err: invalidParams},
			want:       acceptedCondition(2, metav1.ConditionTrue, gwv1.GatewayReasonListenersNotValid, listenersNotValid),
		},
		{
			name:       "a failed verdict is stamped with the generation the deployer reconciled",
			generation: 2,
			verdict:    &deployerVerdict{generation: 3, err: invalidParams},
			want:       acceptedCondition(3, metav1.ConditionFalse, gwv1.GatewayReasonInvalidParameters, invalidParams.Error()),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{Namespace: acceptedGWNN.Namespace, Name: acceptedGWNN.Name, Generation: tt.generation},
				Spec:       gwv1.GatewaySpec{Listeners: []gwv1.Listener{{Name: "http", Port: 9091}}},
				Status: gwv1.GatewayStatus{
					Conditions: []metav1.Condition{{Type: "example.com/Foreign", Status: metav1.ConditionTrue, Reason: "Foreign"}},
					Listeners:  []gwv1.ListenerStatus{{Name: "http", SupportedKinds: []gwv1.RouteGroupKind{}}},
				},
			}
			if tt.live != nil {
				gw.Status.Conditions = append(gw.Status.Conditions, *tt.live)
			}
			report := reduceGateway(t, gw, tt.noValidListeners, tt.verdict)

			status := BuildGWStatus(report, *gw, nil)
			require.NotNil(t, status)
			got := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionAccepted))
			require.NotNil(t, got, "Accepted condition should be set")
			require.Equal(t, tt.want.Status, got.Status)
			require.Equal(t, tt.want.Reason, got.Reason)
			require.Equal(t, tt.want.Message, got.Message)
			require.Equal(t, tt.want.ObservedGeneration, got.ObservedGeneration)
			require.NotNil(t, meta.FindStatusCondition(status.Conditions, "example.com/Foreign"),
				"conditions we do not own must survive")

			// Writing the result back and rebuilding must not change it again; otherwise every
			// write would trigger another.
			gw.Status = *status
			require.Equal(t, status, BuildGWStatus(report, *gw, nil), "status should be a fixed point")
		})
	}
}

// TestBuildGWStatusDeployerConditions tests how BuildGWStatus applies the conditions, other
// than Accepted, in the deployer's verdict.
func TestBuildGWStatusDeployerConditions(t *testing.T) {
	const bootstrapType = "kgateway.dev/BootstrapApplied"
	bootstrapCondition := func(generation int64, status metav1.ConditionStatus, reason string) metav1.Condition {
		return metav1.Condition{
			Type:               bootstrapType,
			Status:             status,
			Reason:             reason,
			Message:            reason + " message",
			ObservedGeneration: generation,
		}
	}
	owned := []string{bootstrapType}
	tests := []struct {
		name       string
		generation int64
		live       *metav1.Condition
		verdict    *deployerVerdict
		want       *metav1.Condition
	}{
		{
			name:       "a verdict sets its condition",
			generation: 1,
			verdict: &deployerVerdict{generation: 1, conds: DeployerConditions{
				Conditions: []metav1.Condition{bootstrapCondition(1, metav1.ConditionTrue, "Applied")},
				OwnedTypes: owned,
			}},
			want: new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
		},
		{
			name:       "a verdict replaces the live condition",
			generation: 2,
			live:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
			verdict: &deployerVerdict{generation: 2, conds: DeployerConditions{
				Conditions: []metav1.Condition{bootstrapCondition(2, metav1.ConditionFalse, "ValidationFailed")},
				OwnedTypes: owned,
			}},
			want: new(bootstrapCondition(2, metav1.ConditionFalse, "ValidationFailed")),
		},
		{
			name:       "a verdict that owns the type and does not set it removes the live condition",
			generation: 1,
			live:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
			verdict:    &deployerVerdict{generation: 1, conds: DeployerConditions{OwnedTypes: owned}},
		},
		{
			name:       "a verdict that does not own the type keeps the live condition",
			generation: 2,
			live:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
			verdict:    &deployerVerdict{generation: 2},
			want:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
		},
		{
			// The status writer has not written the earlier verdict's condition yet, so the
			// live Gateway does not have it.
			name:       "a verdict with no conditions keeps the condition of the verdict before it",
			generation: 2,
			verdict: &deployerVerdict{generation: 2, earlier: &deployerVerdict{generation: 1, conds: DeployerConditions{
				Conditions: []metav1.Condition{bootstrapCondition(1, metav1.ConditionTrue, "Applied")},
				OwnedTypes: owned,
			}}},
			want: new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
		},
		{
			name:       "before the deployer's first pass, the live condition is kept",
			generation: 1,
			live:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
			want:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
		},
		{
			name:       "a verdict on an older generation keeps the live condition",
			generation: 2,
			live:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
			verdict:    &deployerVerdict{generation: 1, conds: DeployerConditions{OwnedTypes: owned}},
			want:       new(bootstrapCondition(1, metav1.ConditionTrue, "Applied")),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Build a Gateway with a foreign condition and the live condition.
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{Namespace: acceptedGWNN.Namespace, Name: acceptedGWNN.Name, Generation: tt.generation},
				Spec:       gwv1.GatewaySpec{Listeners: []gwv1.Listener{{Name: "http", Port: 9091}}},
				Status: gwv1.GatewayStatus{
					Conditions: []metav1.Condition{{Type: "example.com/Foreign", Status: metav1.ConditionTrue, Reason: "Foreign"}},
					Listeners:  []gwv1.ListenerStatus{{Name: "http", SupportedKinds: []gwv1.RouteGroupKind{}}},
				},
			}
			if tt.live != nil {
				gw.Status.Conditions = append(gw.Status.Conditions, *tt.live)
			}

			// Build the status, and check the condition.
			report := reduceGateway(t, gw, false, tt.verdict)
			status := BuildGWStatus(report, *gw, nil)
			require.NotNil(t, status)
			got := meta.FindStatusCondition(status.Conditions, bootstrapType)
			if tt.want == nil {
				require.Nil(t, got, "the condition should be removed")
			} else {
				require.NotNil(t, got, "the condition should be set")
				require.Equal(t, tt.want.Status, got.Status)
				require.Equal(t, tt.want.Reason, got.Reason)
				require.Equal(t, tt.want.Message, got.Message)
				require.Equal(t, tt.want.ObservedGeneration, got.ObservedGeneration)
			}
			require.NotNil(t, meta.FindStatusCondition(status.Conditions, "example.com/Foreign"),
				"conditions we do not own must survive")

			// Writing the result back and building it again must not change it.
			gw.Status = *status
			require.Equal(t, status, BuildGWStatus(report, *gw, nil), "status should be a fixed point")
		})
	}
}

func TestGatewayParametersStatusOwnedCondition(t *testing.T) {
	const bootstrapType = "kgateway.dev/BootstrapApplied"
	cond := metav1.Condition{Type: bootstrapType, Status: metav1.ConditionTrue, Reason: "Applied", ObservedGeneration: 1}
	params := NewGatewayParametersStatus()

	// Without a verdict, nothing is published.
	_, ok := params.OwnedCondition(acceptedGWNN, bootstrapType)
	require.False(t, ok, "there should be no verdict before the deployer reconciles the Gateway")

	// A verdict that sets the condition returns it.
	params.Set(acceptedGWNN, 1, nil, DeployerConditions{Conditions: []metav1.Condition{cond}, OwnedTypes: []string{bootstrapType}})
	got, ok := params.OwnedCondition(acceptedGWNN, bootstrapType)
	require.True(t, ok)
	require.Equal(t, &cond, got)

	// A verdict that owns the type and does not set it returns nil.
	params.Set(acceptedGWNN, 1, nil, DeployerConditions{OwnedTypes: []string{bootstrapType}})
	got, ok = params.OwnedCondition(acceptedGWNN, bootstrapType)
	require.True(t, ok)
	require.Nil(t, got)

	// A verdict that does not own the type returns false.
	other := types.NamespacedName{Namespace: acceptedGWNN.Namespace, Name: "other"}
	params.Set(other, 1, nil, DeployerConditions{})
	_, ok = params.OwnedCondition(other, bootstrapType)
	require.False(t, ok, "the verdict does not own the type")

	// A nil GatewayParametersStatus publishes nothing.
	var unset *GatewayParametersStatus
	_, ok = unset.OwnedCondition(acceptedGWNN, bootstrapType)
	require.False(t, ok)
}

// TestGatewayParametersStatusKeepsConditions tests that a verdict with no conditions keeps
// the conditions and owned types of the verdict already stored for the Gateway.
func TestGatewayParametersStatusKeepsConditions(t *testing.T) {
	const bootstrapType = "kgateway.dev/BootstrapApplied"
	cond := metav1.Condition{Type: bootstrapType, Status: metav1.ConditionTrue, Reason: "Applied", ObservedGeneration: 1}
	params := NewGatewayParametersStatus()

	// The first verdict has no conditions, and there is none before it to keep.
	params.Set(acceptedGWNN, 1, nil, DeployerConditions{})
	verdict := verdictFor(params, acceptedGWNN)
	require.NotNil(t, verdict)
	require.Empty(t, verdict.Conditions().Conditions)
	require.Empty(t, verdict.Conditions().OwnedTypes)

	// A verdict sets a condition.
	params.Set(acceptedGWNN, 1, nil, DeployerConditions{Conditions: []metav1.Condition{cond}, OwnedTypes: []string{bootstrapType}})

	// A later verdict with no conditions keeps the condition, with the generation it was
	// set for. The verdict's own generation and error are the new ones.
	params.Set(acceptedGWNN, 2, errors.New("invalid parametersRef"), DeployerConditions{})
	verdict = verdictFor(params, acceptedGWNN)
	require.NotNil(t, verdict)
	require.Equal(t, int64(2), verdict.ObservedGeneration())
	require.Equal(t, "invalid parametersRef", verdict.Err())
	require.Equal(t, []metav1.Condition{cond}, verdict.Conditions().Conditions)
	require.Equal(t, []string{bootstrapType}, verdict.Conditions().OwnedTypes)

	// A verdict that owns the type and does not set it removes the condition. A later
	// verdict with no conditions does not set the condition again.
	params.Set(acceptedGWNN, 2, nil, DeployerConditions{OwnedTypes: []string{bootstrapType}})
	params.Set(acceptedGWNN, 3, nil, DeployerConditions{})
	got, ok := params.OwnedCondition(acceptedGWNN, bootstrapType)
	require.True(t, ok, "the verdict should still own the type")
	require.Nil(t, got, "the condition should stay removed")
}

// verdictFor reads the deployer's verdict for gw from the contributions it publishes.
func verdictFor(params *GatewayParametersStatus, gw types.NamespacedName) *GatewayParametersReport {
	for _, contribution := range params.Contributions().List() {
		if contribution.Target.NamespacedName == gw && contribution.GatewayParameters != nil {
			return contribution.GatewayParameters
		}
	}
	return nil
}

func TestGatewayParametersStatus(t *testing.T) {
	params := NewGatewayParametersStatus()
	require.Nil(t, verdictFor(params, acceptedGWNN), "nothing is recorded before the deployer reconciles the Gateway")

	params.Set(acceptedGWNN, 1, errors.New("invalid parametersRef"), DeployerConditions{})
	verdict := verdictFor(params, acceptedGWNN)
	require.NotNil(t, verdict)
	require.Equal(t, int64(1), verdict.ObservedGeneration())
	require.Equal(t, "invalid parametersRef", verdict.Err())

	params.Set(acceptedGWNN, 2, nil, DeployerConditions{})
	verdict = verdictFor(params, acceptedGWNN)
	require.NotNil(t, verdict)
	require.Equal(t, int64(2), verdict.ObservedGeneration())
	require.Empty(t, verdict.Err())
	require.Len(t, params.Contributions().List(), 1, "a Gateway has one verdict")

	require.Nil(t, ReduceStatusContributions(params.Contributions().List()).Gateway,
		"a verdict alone, before translation reports on the Gateway, writes nothing")

	params.Remove(acceptedGWNN)
	require.Nil(t, verdictFor(params, acceptedGWNN))

	var unset *GatewayParametersStatus
	unset.Set(acceptedGWNN, 1, errors.New("ignored"), DeployerConditions{})
	unset.Remove(acceptedGWNN)
}

func TestGatewayParametersReportEqual(t *testing.T) {
	base := &GatewayParametersReport{observedGeneration: 1, err: "invalid"}
	require.True(t, gatewayParametersReportEqual(base, &GatewayParametersReport{observedGeneration: 1, err: "invalid"}))
	require.False(t, gatewayParametersReportEqual(base, &GatewayParametersReport{observedGeneration: 2, err: "invalid"}),
		"Equals should compare observedGeneration")
	require.False(t, gatewayParametersReportEqual(base, &GatewayParametersReport{observedGeneration: 1}),
		"Equals should compare err")
	require.False(t, gatewayParametersReportEqual(base, nil))
	withCondition := &GatewayParametersReport{observedGeneration: 1, err: "invalid", conditions: DeployerConditions{
		Conditions: []metav1.Condition{{Type: "kgateway.dev/BootstrapApplied", Status: metav1.ConditionTrue, Reason: "Applied"}},
	}}
	require.False(t, gatewayParametersReportEqual(base, withCondition), "Equals should compare conditions")
	withOwnedType := &GatewayParametersReport{observedGeneration: 1, err: "invalid", conditions: DeployerConditions{
		OwnedTypes: []string{"kgateway.dev/BootstrapApplied"},
	}}
	require.False(t, gatewayParametersReportEqual(base, withOwnedType), "Equals should compare owned condition types")

	report := &GatewayReport{parameters: base}
	require.False(t, gatewayReportEqual(report, &GatewayReport{}), "GatewayReport equality should compare parameters")
}
