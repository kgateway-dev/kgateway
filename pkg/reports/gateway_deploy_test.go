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

var deployGWNN = types.NamespacedName{Namespace: "default", Name: "gw"}

// reduceGatewayWithDeploy reduces the translation report and the deployer's deploy verdict
// for the Gateway the way the status syncer does: as two contributions to the same target.
func reduceGatewayWithDeploy(t *testing.T, gw *gwv1.Gateway, invalidProgrammed bool, verdict *deployerVerdict) *GatewayReport {
	t.Helper()
	rm := NewReportMap()
	gwReporter := NewReporter(&rm).Gateway(gw)
	gwReporter.Listener(&gw.Spec.Listeners[0])
	if invalidProgrammed {
		gwReporter.SetCondition(reporter.GatewayCondition{
			Type:    gwv1.GatewayConditionProgrammed,
			Status:  metav1.ConditionFalse,
			Reason:  gwv1.GatewayReasonInvalid,
			Message: "No valid listeners",
		})
	}
	contributions := StatusContributionsFromReportMap(StatusSource{Kind: GatewayStatusSource, Name: "default/gw"}, rm)
	if verdict != nil {
		deploy := NewGatewayDeployStatus()
		deploy.Set(deployGWNN, verdict.generation, verdict.err)
		contributions = append(contributions, deploy.Contributions().List()...)
	}
	return ReduceStatusContributions(contributions).Gateway
}

func programmedCondition(generation int64, status metav1.ConditionStatus, reason gwv1.GatewayConditionReason, message string) metav1.Condition {
	return metav1.Condition{
		Type:               string(gwv1.GatewayConditionProgrammed),
		Status:             status,
		Reason:             string(reason),
		Message:            message,
		ObservedGeneration: generation,
	}
}

// The status writer is the only writer of the Gateway Programmed condition; the deployer's
// deploy verdict is one of its inputs.
func TestBuildGWStatusProgrammedWithDeployerVerdict(t *testing.T) {
	deployErr := errors.New("failed to apply object /v1, Kind=Service default/gw: spec.ipFamilies: immutable")
	tests := []struct {
		name              string
		generation        int64
		live              *metav1.Condition
		invalidProgrammed bool
		verdict           *deployerVerdict
		want              metav1.Condition
	}{
		{
			name:       "a failed deploy verdict sets Programmed=False/DeployFailed",
			generation: 1,
			verdict:    &deployerVerdict{generation: 1, err: deployErr},
			want:       programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error()),
		},
		{
			name:              "a failed deploy verdict wins over the report's own Programmed",
			generation:        1,
			invalidProgrammed: true,
			verdict:           &deployerVerdict{generation: 1, err: deployErr},
			want:              programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error()),
		},
		{
			name:       "a successful deploy verdict clears DeployFailed",
			generation: 1,
			live:       new(programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error())),
			verdict:    &deployerVerdict{generation: 1},
			want:       programmedCondition(1, metav1.ConditionTrue, gwv1.GatewayReasonProgrammed, GatewayProgrammedMessage),
		},
		{
			name:       "before the deployer's first pass, DeployFailed is kept",
			generation: 1,
			live:       new(programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error())),
			want:       programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error()),
		},
		{
			name:       "before the deployer's first pass, a non-DeployFailed live Programmed=False is not frozen",
			generation: 1,
			live:       new(programmedCondition(1, metav1.ConditionFalse, gwv1.GatewayReasonInvalid, "No valid listeners")),
			want:       programmedCondition(1, metav1.ConditionTrue, gwv1.GatewayReasonProgrammed, GatewayProgrammedMessage),
		},
		{
			name:       "a verdict on an older generation does not clear DeployFailed",
			generation: 2,
			live:       new(programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error())),
			verdict:    &deployerVerdict{generation: 1},
			want:       programmedCondition(1, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error()),
		},
		{
			name:       "a failed verdict on an older generation is not reported against a newer one",
			generation: 2,
			live:       new(programmedCondition(1, metav1.ConditionTrue, gwv1.GatewayReasonProgrammed, GatewayProgrammedMessage)),
			verdict:    &deployerVerdict{generation: 1, err: deployErr},
			want:       programmedCondition(2, metav1.ConditionTrue, gwv1.GatewayReasonProgrammed, GatewayProgrammedMessage),
		},
		{
			name:       "a failed deploy verdict is stamped with the generation the deployer reconciled",
			generation: 2,
			verdict:    &deployerVerdict{generation: 3, err: deployErr},
			want:       programmedCondition(3, metav1.ConditionFalse, GatewayReasonDeployFailed, deployErr.Error()),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw := &gwv1.Gateway{
				ObjectMeta: metav1.ObjectMeta{Namespace: deployGWNN.Namespace, Name: deployGWNN.Name, Generation: tt.generation},
				Spec:       gwv1.GatewaySpec{Listeners: []gwv1.Listener{{Name: "http", Port: 80}}},
				Status: gwv1.GatewayStatus{
					Conditions: []metav1.Condition{{Type: "example.com/Foreign", Status: metav1.ConditionTrue, Reason: "Foreign"}},
					Listeners:  []gwv1.ListenerStatus{{Name: "http", SupportedKinds: []gwv1.RouteGroupKind{}}},
				},
			}
			if tt.live != nil {
				gw.Status.Conditions = append(gw.Status.Conditions, *tt.live)
			}
			report := reduceGatewayWithDeploy(t, gw, tt.invalidProgrammed, tt.verdict)

			status := BuildGWStatus(report, *gw, nil)
			require.NotNil(t, status)
			got := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionProgrammed))
			require.NotNil(t, got, "Programmed condition should be set")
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

func deployVerdictFor(deploy *GatewayDeployStatus, gw types.NamespacedName) *GatewayDeployReport {
	for _, contribution := range deploy.Contributions().List() {
		if contribution.Target.NamespacedName == gw && contribution.GatewayDeploy != nil {
			return contribution.GatewayDeploy
		}
	}
	return nil
}

func TestGatewayDeployStatus(t *testing.T) {
	deploy := NewGatewayDeployStatus()
	require.Nil(t, deployVerdictFor(deploy, deployGWNN), "nothing is recorded before the deployer reconciles the Gateway")

	deploy.Set(deployGWNN, 1, errors.New("failed to apply Service"))
	verdict := deployVerdictFor(deploy, deployGWNN)
	require.NotNil(t, verdict)
	require.Equal(t, int64(1), verdict.ObservedGeneration())
	require.Equal(t, "failed to apply Service", verdict.Err())

	deploy.Set(deployGWNN, 2, nil)
	verdict = deployVerdictFor(deploy, deployGWNN)
	require.NotNil(t, verdict)
	require.Equal(t, int64(2), verdict.ObservedGeneration())
	require.Empty(t, verdict.Err())
	require.Len(t, deploy.Contributions().List(), 1, "a Gateway has one deploy verdict")

	require.Nil(t, ReduceStatusContributions(deploy.Contributions().List()).Gateway,
		"a verdict alone, before translation reports on the Gateway, writes nothing")

	deploy.Remove(deployGWNN)
	require.Nil(t, deployVerdictFor(deploy, deployGWNN))

	var unset *GatewayDeployStatus
	unset.Set(deployGWNN, 1, errors.New("ignored"))
	unset.Remove(deployGWNN)
}

func TestGatewayDeployReportEqual(t *testing.T) {
	base := &GatewayDeployReport{observedGeneration: 1, err: "apply failed"}
	require.True(t, gatewayDeployReportEqual(base, &GatewayDeployReport{observedGeneration: 1, err: "apply failed"}))
	require.False(t, gatewayDeployReportEqual(base, &GatewayDeployReport{observedGeneration: 2, err: "apply failed"}),
		"Equals should compare observedGeneration")
	require.False(t, gatewayDeployReportEqual(base, &GatewayDeployReport{observedGeneration: 1}),
		"Equals should compare err")
	require.False(t, gatewayDeployReportEqual(base, nil))

	report := &GatewayReport{deploy: base}
	require.False(t, gatewayReportEqual(report, &GatewayReport{}), "GatewayReport equality should compare deploy")

	statusReport := StatusReport{GatewayDeploy: base}
	require.False(t, statusReport.Equals(StatusReport{}), "StatusReport equality should compare GatewayDeploy")
}
