package reports

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

type AncestorRefReport struct {
	Conditions      []metav1.Condition
	AttachmentState reporter.PolicyAttachmentState
}

type PolicyReport struct {
	Ancestors          map[ParentRefKey]*AncestorRefReport
	observedGeneration int64
}

func (r *PolicyReport) AncestorRef(ref gwv1.ParentReference) reporter.AncestorRefReporter {
	return r.ancestorRef(ref)
}

func (prr *AncestorRefReport) SetCondition(c reporter.PolicyCondition) {
	// Do not let a later Accepted=True from a valid attachment overwrite an earlier
	// Accepted=False (Invalid) recorded for an invalid attachment on the same ancestor.
	if c.Type == string(shared.PolicyConditionAccepted) && c.Status == metav1.ConditionTrue {
		if existing := meta.FindStatusCondition(prr.Conditions, c.Type); existing != nil &&
			existing.Status == metav1.ConditionFalse && existing.Reason == string(shared.PolicyReasonInvalid) {
			return
		}
	}
	condition := metav1.Condition{
		Type:               c.Type,
		Status:             c.Status,
		Reason:             c.Reason,
		Message:            c.Message,
		ObservedGeneration: c.ObservedGeneration,
	}
	meta.SetStatusCondition(&prr.Conditions, condition)
}

func (prr *AncestorRefReport) SetAttachmentState(
	state reporter.PolicyAttachmentState,
) {
	prr.AttachmentState |= state
}

func (r *statusReporter) Policy(key reporter.PolicyKey, observedGeneration int64) reporter.PolicyReporter {
	pr := r.report.policy(key)
	if pr == nil {
		pr = r.report.newPolicyReport(key, observedGeneration)
	} else {
		pr.observedGeneration = observedGeneration
	}
	return pr
}

func (r *ReportMap) policy(key reporter.PolicyKey) *PolicyReport {
	return r.Policies[key]
}

// PolicyReport returns the report for a policy, or nil if no report is present.
func (r *ReportMap) PolicyReport(key reporter.PolicyKey) *PolicyReport {
	return r.policy(key)
}

// MergePolicyReports folds the policy reports of src into r. When r has no report for a
// policy, src's report is copied in. When r already has one, src's ancestors are added to it,
// and for an ancestor both reports carry, src's entry replaces r's. This is the ancestor merge
// the status reducer applies across contributions, for callers that assemble report maps
// directly.
func (r *ReportMap) MergePolicyReports(src ReportMap) {
	for key, report := range src.Policies {
		if report == nil {
			continue
		}
		if existing := r.Policies[key]; existing != nil {
			mergeAncestorReports(existing, report)
			continue
		}
		r.Policies[key] = clonePolicyReport(report)
	}
}

func (r *ReportMap) newPolicyReport(key reporter.PolicyKey, observedGeneration int64) *PolicyReport {
	pr := &PolicyReport{
		observedGeneration: observedGeneration,
	}
	r.Policies[key] = pr
	return pr
}

func (r *PolicyReport) ancestorRef(parentRef gwv1.ParentReference) *AncestorRefReport {
	key := getParentRefKey(&parentRef)
	if r.Ancestors == nil {
		r.Ancestors = make(map[ParentRefKey]*AncestorRefReport)
	}
	var prr *AncestorRefReport
	prr, ok := r.Ancestors[key]
	if !ok {
		prr = &AncestorRefReport{}
		r.Ancestors[key] = prr
	}
	return prr
}

// ancestorRefs returns a list of ParentReferences associated with the PolicyReport.
func (r *PolicyReport) ancestorRefs() []gwv1.ParentReference {
	var refs []gwv1.ParentReference
	for key := range r.Ancestors {
		var ns *gwv1.Namespace
		if key.Namespace != "" {
			ns = new(gwv1.Namespace(key.Namespace))
		}
		parentRef := gwv1.ParentReference{
			Group:     new(gwv1.Group(key.Group)),
			Kind:      new(gwv1.Kind(key.Kind)),
			Name:      gwv1.ObjectName(key.Name),
			Namespace: ns,
		}
		if key.SectionName != "" {
			parentRef.SectionName = new(gwv1.SectionName(key.SectionName))
		}
		refs = append(refs, parentRef)
	}
	return refs
}

func (r *ReportMap) BuildPolicyStatus(
	key reporter.PolicyKey,
	controller string,
	currentStatus gwv1.PolicyStatus,
) *gwv1.PolicyStatus {
	return BuildPolicyStatus(r.policy(key), key, controller, currentStatus)
}

// BuildPolicyStatus builds a Policy status directly from its typed report fragment.
func BuildPolicyStatus(
	report *PolicyReport,
	key reporter.PolicyKey,
	controller string,
	currentStatus gwv1.PolicyStatus,
) *gwv1.PolicyStatus {
	if report == nil {
		// no report for this policy
		return nil
	}

	ancestorRefs := report.ancestorRefs()
	status := gwv1.PolicyStatus{Ancestors: make([]gwv1.PolicyAncestorStatus, 0, len(ancestorRefs))}

	// Process the parent references to build the RouteParentStatus
	for _, ancestorRef := range ancestorRefs {
		parentStatusReport := report.getAncestorRefOrNil(&ancestorRef)
		if parentStatusReport == nil {
			// report doesn't have an entry for this parentRef, meaning we didn't translate it
			// probably because it's a parent that we don't control (e.g. Gateway from diff. controller)
			continue
		}
		ancestorConditions := ancestorRefConditionsWithDefaults(parentStatusReport.Conditions)

		// Get the status of the current parentRef conditions if they exist
		var currentParentRefConditions []metav1.Condition
		currentParentRefIdx := slices.IndexFunc(currentStatus.Ancestors, func(s gwv1.PolicyAncestorStatus) bool {
			return ParentRefEqual(s.AncestorRef, ancestorRef)
		})
		if currentParentRefIdx != -1 {
			currentParentRefConditions = currentStatus.Ancestors[currentParentRefIdx].Conditions
		}

		// Build and append the Attached Condition.Type
		existingConditions := addAttachmentCondition(ancestorConditions, parentStatusReport.AttachmentState)

		finalConditions := make([]metav1.Condition, 0, len(existingConditions))
		for _, pCondition := range existingConditions {
			pCondition.ObservedGeneration = report.observedGeneration

			// Copy old condition to preserve LastTransitionTime, if it exists
			if cond := meta.FindStatusCondition(currentParentRefConditions, pCondition.Type); cond != nil {
				finalConditions = append(finalConditions, *cond)
			}
			meta.SetStatusCondition(&finalConditions, pCondition)
		}
		// If there are conditions on the route that are not owned by our reporter, include
		// them in the final list of conditions to preserve conditions we do not own
		for _, condition := range currentParentRefConditions {
			if meta.FindStatusCondition(finalConditions, condition.Type) == nil {
				finalConditions = append(finalConditions, condition)
			}
		}

		ancestorStatus := gwv1.PolicyAncestorStatus{
			AncestorRef:    ancestorRef,
			ControllerName: gwv1.GatewayController(controller),
			Conditions:     finalConditions,
		}
		status.Ancestors = append(status.Ancestors, ancestorStatus)
	}

	// Ancestors owned by other controllers are deliberately absent, and so is the Gateway
	// API cap. Both belong to the write path, which is the only layer holding an
	// authoritative read of the live object: statussync.MergePolicyAncestorStatuses
	// re-reads the live status, keeps every foreign ancestor, replaces ours, and caps the
	// result. Preserving and capping here too produced entries the merge discarded and a
	// second cap that had to be kept in lockstep with the first across two packages.
	//
	// currentStatus is still read above, for LastTransitionTime continuity.
	//
	// The sort only makes this function's output deterministic for callers that consume the
	// desired status directly, such as the golden-output translator tests. It does not decide
	// the published order: the merge keeps the live order and appends new entries.
	slices.SortStableFunc(status.Ancestors, func(a, b gwv1.PolicyAncestorStatus) int {
		return strings.Compare(ParentString(a.AncestorRef), ParentString(b.AncestorRef))
	})

	return &status
}

// getAncestorRefOrNil returns a ParentRefReport for the given parentRef if and only if
// that parentRef exists in the report (i.e. the parentRef was encountered during translation)
// If no report is found, nil is returned, signaling this parentRef is unknown to the report
func (r *PolicyReport) getAncestorRefOrNil(parentRef *gwv1.ParentReference) *AncestorRefReport {
	key := getParentRefKey(parentRef)
	return r.Ancestors[key]
}

func ancestorRefConditionsWithDefaults(conditions []metav1.Condition) []metav1.Condition {
	out := slices.Clone(conditions)
	if cond := meta.FindStatusCondition(out, string(shared.PolicyConditionAccepted)); cond == nil {
		meta.SetStatusCondition(&out, metav1.Condition{
			Type:   string(shared.PolicyConditionAccepted),
			Status: metav1.ConditionFalse,
			Reason: string(shared.PolicyReasonPending),
		})
	}
	if cond := meta.FindStatusCondition(out, string(shared.PolicyConditionAttached)); cond == nil {
		meta.SetStatusCondition(&out, metav1.Condition{
			Type:   string(shared.PolicyConditionAttached),
			Status: metav1.ConditionFalse,
			Reason: string(shared.PolicyReasonPending),
		})
	}
	return out
}

func addAttachmentCondition(conditions []metav1.Condition, attachmentState reporter.PolicyAttachmentState) []metav1.Condition {
	if attachmentState == reporter.PolicyAttachmentStatePending {
		// no attachment state set, return the conditions as is
		return conditions
	}
	// Preserve an explicit Accepted=False (Invalid) or Attached=False (Invalid) condition so
	// another valid target on the same ancestor does not falsely report "Attached to all targets".
	if cond := meta.FindStatusCondition(conditions, string(shared.PolicyConditionAccepted)); cond != nil &&
		cond.Status == metav1.ConditionFalse && cond.Reason == string(shared.PolicyReasonInvalid) {
		return conditions
	}
	if cond := meta.FindStatusCondition(conditions, string(shared.PolicyConditionAttached)); cond != nil &&
		cond.Status == metav1.ConditionFalse && cond.Reason == string(shared.PolicyReasonInvalid) {
		return conditions
	}

	// avoid modifying the existing Conditions on the report
	existing := slices.Clone(conditions)

	switch {
	case attachmentState.Has(reporter.PolicyAttachmentStateOverridden):
		meta.SetStatusCondition(&existing, metav1.Condition{
			Type:    string(shared.PolicyConditionAttached),
			Status:  metav1.ConditionFalse,
			Reason:  string(shared.PolicyReasonOverridden),
			Message: reporter.PolicyOverriddenMsg,
		})

	case attachmentState.Has(reporter.PolicyAttachmentStateMerged):
		meta.SetStatusCondition(&existing, metav1.Condition{
			Type:    string(shared.PolicyConditionAttached),
			Status:  metav1.ConditionTrue,
			Reason:  string(shared.PolicyReasonMerged),
			Message: reporter.PolicyMergedMsg,
		})

	case attachmentState.Has(reporter.PolicyAttachmentStateAttached):
		meta.SetStatusCondition(&existing, metav1.Condition{
			Type:    string(shared.PolicyConditionAttached),
			Status:  metav1.ConditionTrue,
			Reason:  string(shared.PolicyReasonAttached),
			Message: reporter.PolicyAttachedMsg,
		})
	}

	return existing
}
