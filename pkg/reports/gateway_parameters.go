package reports

import (
	"slices"

	"istio.io/istio/pkg/kube/krt"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
)

// GatewayParametersReport is the Gateway deployer's report on one generation of a Gateway:
//   - Whether its objects could be built from its infrastructure parameters.
//   - The other conditions the deployer reports on the Gateway, such as
//     kgateway.dev/BootstrapApplied.
//
// It reaches the Gateway status writer as a status contribution of its own source kind. That
// keeps the status writer the only writer of the Gateway's conditions.
type GatewayParametersReport struct {
	// observedGeneration is the Gateway generation the deployer reconciled.
	observedGeneration int64
	// err is why the objects could not be built; empty when they could.
	err string
	// conditions are the other conditions the deployer reports on the Gateway.
	conditions DeployerConditions
}

// DeployerConditions are the conditions, other than Accepted, that the Gateway deployer
// reports on a Gateway. The zero value sets and owns no condition, so the Gateway keeps the
// conditions it has.
type DeployerConditions struct {
	// Conditions are set on the Gateway's status. Each one has its ObservedGeneration set.
	Conditions []metav1.Condition
	// OwnedTypes are the condition types the deployer manages. A type listed here and absent
	// from Conditions is removed from the Gateway's status.
	OwnedTypes []string
}

// ObservedGeneration is the Gateway generation the deployer reconciled.
func (r *GatewayParametersReport) ObservedGeneration() int64 {
	return r.observedGeneration
}

// Err is why the Gateway's objects could not be built, or empty if they could.
func (r *GatewayParametersReport) Err() string {
	return r.err
}

// Conditions are the other conditions the deployer reports on the Gateway.
func (r *GatewayParametersReport) Conditions() DeployerConditions {
	return r.conditions
}

func gatewayParametersReportEqual(a, b *GatewayParametersReport) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.observedGeneration == b.observedGeneration &&
		a.err == b.err &&
		conditionsEqual(a.conditions.Conditions, b.conditions.Conditions) &&
		slices.Equal(a.conditions.OwnedTypes, b.conditions.OwnedTypes)
}

func cloneGatewayParametersReport(in *GatewayParametersReport) *GatewayParametersReport {
	if in == nil {
		return nil
	}
	out := *in
	out.conditions = DeployerConditions{
		Conditions: slices.Clone(in.conditions.Conditions),
		OwnedTypes: slices.Clone(in.conditions.OwnedTypes),
	}
	return &out
}

var gatewayParametersSource = StatusSource{Kind: GatewayParametersStatusSource, Name: "deployer"}

func gatewayParametersContribution(gw types.NamespacedName, report *GatewayParametersReport) StatusContribution {
	return StatusContribution{
		Target:       StatusKey{GroupKind: wellknown.GatewayGVK.GroupKind(), NamespacedName: gw},
		Source:       gatewayParametersSource,
		StatusReport: StatusReport{GatewayParameters: report},
	}
}

// GatewayParametersStatus is where the Gateway deployer publishes its verdict on each
// Gateway it reconciles. Its Contributions join the status contribution pipeline.
//
// A Gateway without an entry has not been reconciled by this replica's deployer yet; the
// status writer then keeps whatever InvalidParameters verdict the Gateway already carries
// rather than clearing it. That is what lets a new leader's status writer start before the
// deployer's first pass without the two disagreeing, and without either waiting on the other.
//
// All methods are no-ops on a nil receiver, so a deployer built without one reports nothing.
type GatewayParametersStatus struct {
	col krt.StaticCollection[StatusContribution]
}

func NewGatewayParametersStatus(opts ...krt.CollectionOption) *GatewayParametersStatus {
	return &GatewayParametersStatus{col: krt.NewMutableCollection[StatusContribution](nil, nil, opts...)}
}

// Contributions returns the deployer's status contributions. It is always synced: an entry
// that has not been published yet is handled by the status writer, not by a sync barrier.
func (s *GatewayParametersStatus) Contributions() krt.Collection[StatusContribution] {
	return s.col.AsCollection()
}

// Set records the deployer's report on generation of gw:
//   - err is why its objects could not be built from its parameters, or nil if they could.
//   - conds are the other conditions the deployer reports on gw. When conds is the zero
//     value, the conditions and owned types already stored for gw are kept. The status
//     writer may not have written them to the Gateway yet.
//
// Setting an unchanged report is a no-op, so deployer retries do not reach the status writer.
func (s *GatewayParametersStatus) Set(gw types.NamespacedName, generation int64, err error, conds DeployerConditions) {
	if s == nil {
		return
	}

	// Keep the stored conditions when none are given.
	if len(conds.Conditions) == 0 && len(conds.OwnedTypes) == 0 {
		if stored := s.report(gw); stored != nil {
			conds = stored.conditions
		}
	}

	// Store the report.
	report := cloneGatewayParametersReport(&GatewayParametersReport{observedGeneration: generation, conditions: conds})
	if err != nil {
		report.err = err.Error()
	}
	s.col.ConditionalUpdateObject(gatewayParametersContribution(gw, report))
}

// OwnedCondition returns the condition of type condType in the report last set for gw. It
// returns nil when that report owns condType but does not set it. The bool is false when
// there is no report for gw, or the report does not own condType.
func (s *GatewayParametersStatus) OwnedCondition(gw types.NamespacedName, condType string) (*metav1.Condition, bool) {
	if s == nil {
		return nil, false
	}
	stored := s.report(gw)
	if stored == nil || !slices.Contains(stored.conditions.OwnedTypes, condType) {
		return nil, false
	}
	return meta.FindStatusCondition(stored.conditions.Conditions, condType), true
}

// report returns the report last set for gw, or nil when there is none.
func (s *GatewayParametersStatus) report(gw types.NamespacedName) *GatewayParametersReport {
	contribution := s.col.GetKey(gatewayParametersContribution(gw, nil).ResourceName())
	if contribution == nil {
		return nil
	}
	return contribution.GatewayParameters
}

// Remove forgets gw, for a Gateway that is gone or no longer ours.
func (s *GatewayParametersStatus) Remove(gw types.NamespacedName) {
	if s == nil {
		return
	}
	s.col.DeleteObject(gatewayParametersContribution(gw, nil).ResourceName())
}

// gatewayAccepted applies the deployer's verdict to the Accepted condition the report would
// otherwise publish, in this order of precedence:
//
//  1. The deployer has reconciled this generation (or a later one) and failed:
//     Accepted=False/InvalidParameters, at the generation the deployer reconciled. This wins
//     over every Accepted the report or BuildGWStatus derived, including ListenersNotValid.
//  2. The deployer has reconciled this generation and succeeded: the report's own Accepted.
//  3. The deployer has not reconciled this generation yet (a new leader before its first pass,
//     or a spec edit it has not caught up with): an InvalidParameters verdict already on the
//     Gateway is kept as it is, generation included, until the deployer says otherwise.
//
// In cases 1 and 3 the condition carries its own ObservedGeneration, which BuildGWStatus keeps.
func gatewayAccepted(
	conditions []metav1.Condition,
	gw *gwv1.Gateway,
	reportGeneration int64,
	params *GatewayParametersReport,
) []metav1.Condition {
	if params != nil && params.observedGeneration >= reportGeneration {
		if params.err != "" {
			meta.SetStatusCondition(&conditions, metav1.Condition{
				Type:               string(gwv1.GatewayConditionAccepted),
				Status:             metav1.ConditionFalse,
				Reason:             string(gwv1.GatewayReasonInvalidParameters),
				Message:            params.err,
				ObservedGeneration: params.observedGeneration,
			})
		}
		return conditions
	}
	live := meta.FindStatusCondition(gw.Status.Conditions, string(gwv1.GatewayConditionAccepted))
	if !isInvalidParameters(live) {
		return conditions
	}
	meta.SetStatusCondition(&conditions, *live)
	return conditions
}

// deployerConditions sets the conditions in the deployer's report when the report is on
// reportGeneration or a later one. It also returns the condition types the report owns, so
// BuildGWStatus does not keep a condition of one of those types from the live Gateway.
//
// A report on an older generation, or no report, sets and owns nothing. The Gateway then
// keeps the deployer's conditions it has until the deployer reconciles the current
// generation. This covers a new leader before the deployer's first pass, and a spec edit the
// deployer has not reconciled yet.
func deployerConditions(
	conditions []metav1.Condition,
	reportGeneration int64,
	params *GatewayParametersReport,
) ([]metav1.Condition, []string) {
	if params == nil || params.observedGeneration < reportGeneration {
		return conditions, nil
	}
	for _, c := range params.conditions.Conditions {
		meta.SetStatusCondition(&conditions, c)
	}
	return conditions, params.conditions.OwnedTypes
}

func isInvalidParameters(cond *metav1.Condition) bool {
	return cond != nil &&
		cond.Status == metav1.ConditionFalse &&
		cond.Reason == string(gwv1.GatewayReasonInvalidParameters)
}
