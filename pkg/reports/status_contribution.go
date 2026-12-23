package reports

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
)

// StatusKey is the version-independent identity of a status owner. Multiple
// served API versions of a Gateway API resource share storage and status, and
// the version a status is written back through comes from the object's own
// TypeMeta at write time, never from a contribution.
type StatusKey struct {
	schema.GroupKind
	types.NamespacedName
}

func (k StatusKey) String() string {
	return k.Group + "/" + k.Kind + "/" + k.Namespace + "/" + k.Name
}

type StatusSourceKind string

const (
	GatewayStatusSource       StatusSourceKind = "gateway"
	BackendPolicyStatusSource StatusSourceKind = "backend-policy"
	BackendStatusSource       StatusSourceKind = "backend-status"
	// PolicyTargetStatusSource contributions come from checking a policy's own targetRefs
	// against the objects they name, independently of any Gateway translation. They are the
	// only source that can report on a policy whose target does not exist.
	PolicyTargetStatusSource StatusSourceKind = "policy-target"
	// GatewayParametersStatusSource contributions are the Gateway deployer's verdict on a
	// Gateway's infrastructure parameters; see GatewayParametersStatus.
	GatewayParametersStatusSource StatusSourceKind = "gateway-parameters"
	// GatewayDeployStatusSource contributions are the Gateway deployer's verdict on applying
	// a Gateway's proxy objects; see GatewayDeployStatus.
	GatewayDeployStatusSource StatusSourceKind = "gateway-deploy"
)

// StatusSource identifies the translation unit that produced a contribution.
// Kind is used for semantic selection; Name provides uniqueness within that
// producer kind.
type StatusSource struct {
	Kind StatusSourceKind
	Name string
}

func (s StatusSource) String() string {
	return string(s.Kind) + "/" + s.Name
}

// StatusReport is the compact report fragment retained for one status owner.
// Exactly one field is populated in a contribution. A reduction folds GatewayParameters
// and GatewayDeploy into Gateway, so it never carries either field itself.
type StatusReport struct {
	Gateway           *GatewayReport
	GatewayParameters *GatewayParametersReport
	GatewayDeploy     *GatewayDeployReport
	ListenerSet       *ListenerSetReport
	Route             *RouteReport
	Policy            *PolicyReport
	Backend           *BackendReport
}

func (r StatusReport) Equals(other StatusReport) bool {
	return gatewayReportEqual(r.Gateway, other.Gateway) &&
		gatewayParametersReportEqual(r.GatewayParameters, other.GatewayParameters) &&
		gatewayDeployReportEqual(r.GatewayDeploy, other.GatewayDeploy) &&
		listenerSetReportEqual(r.ListenerSet, other.ListenerSet) &&
		routeReportEqual(r.Route, other.Route) &&
		policyReportEqual(r.Policy, other.Policy) &&
		backendReportEqual(r.Backend, other.Backend)
}

// StatusContribution is one translation unit's status facts for one Kubernetes
// object. Exactly one report field is populated. Source is a stable identity for
// the producer (for example, a Gateway or Backend), allowing multiple producers
// to contribute independently to the same target.
type StatusContribution struct {
	Target StatusKey
	Source StatusSource
	StatusReport
}

func (c StatusContribution) ResourceName() string {
	return c.Target.Group + "/" + c.Target.Kind + "/" + c.Target.Namespace + "/" + c.Target.Name + "/" +
		string(c.Source.Kind) + "/" + c.Source.Name
}

func (c StatusContribution) Equals(other StatusContribution) bool {
	return c.Target == other.Target &&
		c.Source == other.Source &&
		c.StatusReport.Equals(other.StatusReport)
}

// StatusContributionsFromReportMap splits a translation-local ReportMap into
// independently keyed status contributions. It transfers ownership of the
// report fragments to the returned contributions; callers must not mutate the
// input afterward. The result is deterministically sorted without formatting
// keys in the comparator.
func StatusContributionsFromReportMap(source StatusSource, reportMap ReportMap) []StatusContribution {
	listenerSetCount := 0
	for _, byName := range reportMap.ListenerSets {
		listenerSetCount += len(byName)
	}
	contributions := make([]StatusContribution, 0,
		len(reportMap.Gateways)+listenerSetCount+
			len(reportMap.HTTPRoutes)+len(reportMap.GRPCRoutes)+
			len(reportMap.TCPRoutes)+len(reportMap.TLSRoutes)+
			len(reportMap.Policies)+len(reportMap.Backends),
	)

	for nn, report := range reportMap.Gateways {
		if report != nil {
			contributions = append(contributions, StatusContribution{
				Target:       StatusKey{GroupKind: wellknown.GatewayGVK.GroupKind(), NamespacedName: nn},
				Source:       source,
				StatusReport: StatusReport{Gateway: report},
			})
		}
	}
	for gvk, byName := range reportMap.ListenerSets {
		for nn, report := range byName {
			if report != nil {
				contributions = append(contributions, StatusContribution{
					Target:       StatusKey{GroupKind: gvk.GroupKind(), NamespacedName: nn},
					Source:       source,
					StatusReport: StatusReport{ListenerSet: report},
				})
			}
		}
	}
	appendRoutes := func(gvk schema.GroupVersionKind, reportsByName map[types.NamespacedName]*RouteReport) {
		for nn, report := range reportsByName {
			if report != nil {
				contributions = append(contributions, StatusContribution{
					Target:       StatusKey{GroupKind: gvk.GroupKind(), NamespacedName: nn},
					Source:       source,
					StatusReport: StatusReport{Route: report},
				})
			}
		}
	}
	appendRoutes(wellknown.HTTPRouteGVK, reportMap.HTTPRoutes)
	appendRoutes(wellknown.GRPCRouteGVK, reportMap.GRPCRoutes)
	appendRoutes(wellknown.TCPRouteGVK, reportMap.TCPRoutes)
	appendRoutes(wellknown.TLSRouteGVK, reportMap.TLSRoutes)

	for key, report := range reportMap.Policies {
		if report != nil {
			contributions = append(contributions, StatusContribution{
				Target: StatusKey{
					GroupKind:      schema.GroupKind{Group: key.Group, Kind: key.Kind},
					NamespacedName: types.NamespacedName{Namespace: key.Namespace, Name: key.Name},
				},
				Source:       source,
				StatusReport: StatusReport{Policy: report},
			})
		}
	}
	for nn, report := range reportMap.Backends {
		if report != nil {
			contributions = append(contributions, StatusContribution{
				Target:       StatusKey{GroupKind: wellknown.BackendGVK.GroupKind(), NamespacedName: nn},
				Source:       source,
				StatusReport: StatusReport{Backend: report},
			})
		}
	}

	slices.SortFunc(contributions, compareStatusContributions)
	return contributions
}

// compareStatusContributions orders contributions by their complete identity, so no ties
// remain and a stable sort is not needed. The comparisons are chained rather than passed to
// cmp.Or because cmp.Or is an ordinary variadic call: it would run all six on every
// comparison, and this sorts one entry per translated route on every Gateway translation.
func compareStatusContributions(a, b StatusContribution) int {
	if c := strings.Compare(a.Target.Group, b.Target.Group); c != 0 {
		return c
	}
	if c := strings.Compare(a.Target.Kind, b.Target.Kind); c != 0 {
		return c
	}
	if c := strings.Compare(a.Target.Namespace, b.Target.Namespace); c != 0 {
		return c
	}
	if c := strings.Compare(a.Target.Name, b.Target.Name); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.Source.Kind), string(b.Source.Kind)); c != 0 {
		return c
	}
	return strings.Compare(a.Source.Name, b.Source.Name)
}

// ReduceStatusContributions combines contributions for one target into a
// compact fragment. The result owns its reports and can be retained safely.
//
// It reorders contributions in place. The production caller passes a krt.Fetch result,
// which is freshly allocated per call — the index Lookup builds the slice, and Fetch itself
// already FilterInPlaces it — and this runs once per status owner on every recompute that
// touches it, so a defensive copy here is one wasted allocation per owner per event.
// That is a coupling to krt's allocation behavior, so it is pinned by
// TestFetchedContributionsAreNotAliasedByIndexStorage in pkg/pluginsdk/statussync: an upstream
// bump that started handing back index-owned storage fails there rather than silently
// corrupting the index. Callers that need their own ordering back must pass a copy.
func ReduceStatusContributions(contributions []StatusContribution) StatusReport {
	slices.SortFunc(contributions, compareStatusContributions)
	var reduced StatusReport
	// Only the source of the previously seen contribution needs tracking: the reports
	// themselves say whether one was seen, since a non-nil contribution always clones to a
	// non-nil report.
	var gatewaySource, listenerSetSource, backendSource, gatewayParametersSource, gatewayDeploySource StatusSource
	var gatewayParameters *GatewayParametersReport
	var gatewayDeploy *GatewayDeployReport
	for _, contribution := range contributions {
		switch {
		case contribution.Gateway != nil:
			warnOnMultipleSingleWriterContributions("Gateway", contribution, gatewaySource, reduced.Gateway != nil)
			reduced.Gateway = cloneGatewayReport(contribution.Gateway)
			gatewaySource = contribution.Source
		case contribution.GatewayParameters != nil:
			warnOnMultipleSingleWriterContributions("GatewayParameters", contribution, gatewayParametersSource, gatewayParameters != nil)
			gatewayParameters = cloneGatewayParametersReport(contribution.GatewayParameters)
			gatewayParametersSource = contribution.Source
		case contribution.GatewayDeploy != nil:
			warnOnMultipleSingleWriterContributions("GatewayDeploy", contribution, gatewayDeploySource, gatewayDeploy != nil)
			gatewayDeploy = cloneGatewayDeployReport(contribution.GatewayDeploy)
			gatewayDeploySource = contribution.Source
		case contribution.ListenerSet != nil:
			warnOnMultipleSingleWriterContributions("ListenerSet", contribution, listenerSetSource, reduced.ListenerSet != nil)
			reduced.ListenerSet = cloneListenerSetReport(contribution.ListenerSet)
			listenerSetSource = contribution.Source
		case contribution.Route != nil:
			if reduced.Route == nil {
				reduced.Route = cloneRouteReport(contribution.Route)
			} else {
				mergeParentReports(reduced.Route, contribution.Route)
			}
		case contribution.Policy != nil:
			if reduced.Policy == nil {
				reduced.Policy = clonePolicyReport(contribution.Policy)
			} else {
				mergeAncestorReports(reduced.Policy, contribution.Policy)
			}
		case contribution.Backend != nil:
			warnOnMultipleSingleWriterContributions("Backend", contribution, backendSource, reduced.Backend != nil)
			reduced.Backend = cloneBackendReport(contribution.Backend)
			backendSource = contribution.Source
		}
	}
	// The deployer's verdicts are not competing Gateway reports but inputs to it, merged
	// after the loop so the order the sources sort in cannot drop them. BuildGWStatus
	// decides how they take precedence over the translation report's own Accepted and
	// Programmed conditions. Every Gateway the deployer reconciles is translated too, and
	// translation always reports on a Gateway's listeners, so a verdict with no report only
	// exists until translation catches up.
	if reduced.Gateway != nil {
		if gatewayParameters != nil {
			reduced.Gateway.parameters = gatewayParameters
		}
		if gatewayDeploy != nil {
			reduced.Gateway.deploy = gatewayDeploy
		}
	}
	return reduced
}

// Gateway, ListenerSet, and Backend reports are complete owner snapshots, not
// independently keyed facts like route parents or policy ancestors. Their
// current producers are therefore intentionally single-writer. Keep the
// deterministic last-writer behavior for resilience, but make any violation of
// that topology visible rather than silently discarding one producer's report.
func warnOnMultipleSingleWriterContributions(kind string, replacement StatusContribution, previous StatusSource, hasPrevious bool) {
	if !hasPrevious {
		return
	}
	logger.Warn("multiple status contributions for single-writer report kind; replacing earlier contribution",
		"report_kind", kind,
		"target", replacement.Target.String(),
		"previous_source", previous.String(),
		"replacement_source", replacement.Source.String(),
	)
}
