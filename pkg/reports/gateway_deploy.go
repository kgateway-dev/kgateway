package reports

import (
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
)

// GatewayReasonDeployFailed is used with the Gateway "Programmed" condition when the
// Gateway deployer fails to apply one or more proxy resources (for example, when the
// API server rejects an immutable field update on the proxy Service).
const GatewayReasonDeployFailed gwv1.GatewayConditionReason = "DeployFailed"

// GatewayDeployReport is the Gateway deployer's verdict on applying one generation of a
// Gateway's rendered proxy objects. It reaches the Gateway status writer as a status
// contribution of its own source kind, which keeps that writer the only writer of the
// Gateway's Programmed condition.
type GatewayDeployReport struct {
	// observedGeneration is the Gateway generation the deployer reconciled.
	observedGeneration int64
	// err is why one or more objects could not be applied; empty when all succeeded.
	err string
}

// ObservedGeneration is the Gateway generation the deployer reconciled.
func (r *GatewayDeployReport) ObservedGeneration() int64 {
	return r.observedGeneration
}

// Err is why applying the Gateway's proxy objects failed, or empty if all succeeded.
func (r *GatewayDeployReport) Err() string {
	return r.err
}

func gatewayDeployReportEqual(a, b *GatewayDeployReport) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.observedGeneration == b.observedGeneration && a.err == b.err
}

func cloneGatewayDeployReport(in *GatewayDeployReport) *GatewayDeployReport {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

var gatewayDeploySource = StatusSource{Kind: GatewayDeployStatusSource, Name: "deployer"}

func gatewayDeployContribution(gw types.NamespacedName, report *GatewayDeployReport) StatusContribution {
	return StatusContribution{
		Target:       StatusKey{GroupKind: wellknown.GatewayGVK.GroupKind(), NamespacedName: gw},
		Source:       gatewayDeploySource,
		StatusReport: StatusReport{GatewayDeploy: report},
	}
}

// GatewayDeployStatus is where the Gateway deployer publishes its deploy verdict on each
// Gateway it reconciles. Its Contributions join the status contribution pipeline.
//
// A Gateway without an entry has not been reconciled by this replica's deployer yet; the
// status writer then keeps whatever DeployFailed verdict the Gateway already carries
// rather than clearing it. That lets a new leader's status writer start before the
// deployer's first pass without clearing a live failure, and without either waiting on
// the other.
//
// All methods are no-ops on a nil receiver, so a deployer built without one reports nothing.
type GatewayDeployStatus struct {
	col krt.StaticCollection[StatusContribution]
}

func NewGatewayDeployStatus(opts ...krt.CollectionOption) *GatewayDeployStatus {
	return &GatewayDeployStatus{col: krt.NewMutableCollection[StatusContribution](nil, nil, opts...)}
}

// Contributions returns the deployer's deploy status contributions. It is always synced: an
// entry that has not been published yet is handled by the status writer, not by a sync barrier.
func (s *GatewayDeployStatus) Contributions() krt.Collection[StatusContribution] {
	return s.col.AsCollection()
}

// Set records the deployer's deploy verdict on generation of gw: err is why applying one or
// more proxy objects failed, or nil if all succeeded. Setting an unchanged verdict is a no-op,
// so deployer retries do not reach the status writer.
func (s *GatewayDeployStatus) Set(gw types.NamespacedName, generation int64, err error) {
	if s == nil {
		return
	}
	report := &GatewayDeployReport{observedGeneration: generation}
	if err != nil {
		report.err = err.Error()
	}
	s.col.ConditionalUpdateObject(gatewayDeployContribution(gw, report))
}

// Remove forgets gw, for a Gateway that is gone or no longer ours.
func (s *GatewayDeployStatus) Remove(gw types.NamespacedName) {
	if s == nil {
		return
	}
	s.col.DeleteObject(gatewayDeployContribution(gw, nil).ResourceName())
}

// gatewayProgrammed applies the deployer's deploy verdict to the Programmed condition the
// report would otherwise publish, in this order of precedence:
//
//  1. The deployer has reconciled this generation (or a later one) and failed to apply one
//     or more objects: Programmed=False/DeployFailed, at the generation the deployer
//     reconciled.
//  2. The deployer has reconciled this generation and succeeded: the report's own Programmed.
//  3. The deployer has not reconciled this generation yet (a new leader before its first pass,
//     or a spec edit it has not caught up with): a DeployFailed verdict already on the
//     Gateway is kept as it is, generation included, until the deployer says otherwise.
//
// In cases 1 and 3 the condition carries its own ObservedGeneration, which BuildGWStatus keeps.
func gatewayProgrammed(
	conditions []metav1.Condition,
	gw *gwv1.Gateway,
	reportGeneration int64,
	deploy *GatewayDeployReport,
) []metav1.Condition {
	if deploy != nil && deploy.observedGeneration >= reportGeneration {
		if deploy.err != "" {
			meta.SetStatusCondition(&conditions, metav1.Condition{
				Type:               string(gwv1.GatewayConditionProgrammed),
				Status:             metav1.ConditionFalse,
				Reason:             string(GatewayReasonDeployFailed),
				Message:            deploy.err,
				ObservedGeneration: deploy.observedGeneration,
			})
		}
		return conditions
	}
	live := meta.FindStatusCondition(gw.Status.Conditions, string(gwv1.GatewayConditionProgrammed))
	if !isDeployFailed(live) {
		return conditions
	}
	meta.SetStatusCondition(&conditions, *live)
	return conditions
}

func isDeployFailed(cond *metav1.Condition) bool {
	return cond != nil &&
		cond.Status == metav1.ConditionFalse &&
		cond.Reason == string(GatewayReasonDeployFailed)
}
