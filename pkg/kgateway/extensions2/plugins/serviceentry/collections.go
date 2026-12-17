package serviceentry

import (
	"log/slog"
	"strings"

	"google.golang.org/protobuf/proto"
	"istio.io/api/label"
	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/config/schema/gvr"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/kubetypes"
	"istio.io/istio/pkg/maps"
	"istio.io/istio/pkg/slices"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	krtpkg "github.com/kgateway-dev/kgateway/v2/pkg/utils/krtutil"
)

// wrapper around ServiceEntry that allows using FilterSelect and
// FilterSelectsNonEmpty within krt fetches
type seSelector struct {
	*networkingclient.ServiceEntry
}

var (
	_ metav1.Object       = seSelector{}
	_ krt.LabelSelectorer = seSelector{}
	_ controllers.Object  = seSelector{}
)

// serviceEntryKey keys ServiceEntry on its name and namespace
func serviceEntryKey(obj ir.Namespaced) string {
	return obj.GetNamespace() + "/" + obj.GetName()
}

func (s seSelector) ResourceName() string {
	return serviceEntryKey(s.ServiceEntry)
}

func (s seSelector) GetLabelSelector() map[string]string {
	return s.Spec.GetWorkloadSelector().GetLabels()
}

func (s seSelector) Equals(in seSelector) bool {
	// compare basics including ResourceVersion _first_, attempting to short-circuit
	// and avoid calling the more expensive maps.Equal or proto.Equal.
	// We need the more thorough checks because in some environments (like tests)
	// the ResourceVersion won't be updated properly.
	metaEqual := s.ServiceEntry.Name == in.ServiceEntry.Name &&
		s.ServiceEntry.Namespace == in.ServiceEntry.Namespace &&
		s.ServiceEntry.ResourceVersion == in.ServiceEntry.ResourceVersion &&
		maps.Equal(s.ServiceEntry.GetLabels(), in.ServiceEntry.GetLabels()) &&
		maps.Equal(s.ServiceEntry.GetAnnotations(), in.ServiceEntry.GetAnnotations())

	return metaEqual && proto.Equal(&s.ServiceEntry.Spec, &in.ServiceEntry.Spec)
}

// selectedWorkload adds the following to Pods:
// * fields specific to workload entry (portMapping, network, weight)
// * selectedBy pointers to the selecting ServiceEntries
// Usable with FilterSelect
type selectedWorkload struct {
	// the workload that is selected
	krtcollections.LocalityPod
	// the list of ServiceEntry that select this workload
	selectedBy []krt.Named

	// workload entry has workload-level port mappings
	portMapping map[string]uint32
	// network id (istio concept of network)
	network string
	// weight from workloadentry
	weight uint32
}

func (sw selectedWorkload) mapPort(name string, defalutValue int32) int32 {
	if sw.portMapping == nil {
		return defalutValue
	}
	if override := sw.portMapping[name]; override > 0 {
		return int32(override) //nolint:gosec // G115: port numbers are always in valid range (1-65535)
	}
	return defalutValue
}

func (sw selectedWorkload) Equals(o selectedWorkload) bool {
	return o.network == sw.network &&
		sw.LocalityPod.Equals(o.LocalityPod) &&
		slices.Equal(sw.selectedBy, o.selectedBy) &&
		maps.Equal(sw.portMapping, o.portMapping) && sw.weight == o.weight
}

type serviceEntryPlugin struct {
	logger *slog.Logger

	// core inputs
	ServiceEntries  krt.Collection[*networkingclient.ServiceEntry]
	WorkloadEntries krt.Collection[*networkingclient.WorkloadEntry]

	// intermediate collections
	SelectingServiceEntries krt.Collection[seSelector]
	SelectedWorkloads       krt.Collection[selectedWorkload]
	selectedWorkloadsIndex  krt.Index[string, selectedWorkload]

	// output collections
	Backends  krt.Collection[ir.BackendObjectIR]
	Endpoints krt.Collection[ir.EndpointsForBackend]
}

func initServiceEntryCollections(
	commonCols *collections.CommonCollections,
	opts Options,
) serviceEntryPlugin {
	// setup input collections
	weInformer := kclient.NewDelayedInformer[*networkingclient.WorkloadEntry](
		commonCols.Client,
		gvr.WorkloadEntry,
		kubetypes.StandardInformer,
		kclient.Filter{ObjectFilter: commonCols.Client.ObjectFilter()},
	)
	WorkloadEntries := krt.WrapClient(weInformer, commonCols.KrtOpts.ToOptions("WorkloadEntries")...)

	ServiceEntries := filteredServiceEntries(commonCols.ServiceEntries, opts.ServiceEntriesExclusionLabelSelectors)

	// compute intermediate state collections
	SelectingServiceEntries := krt.NewCollection(ServiceEntries, func(ctx krt.HandlerContext, i *networkingclient.ServiceEntry) *seSelector {
		return &seSelector{ServiceEntry: i}
	}, krt.WithName("SelectingServiceEntries"))
	SelectedWorkloads, selectedWorkloadsIndex := selectedWorkloads(
		SelectingServiceEntries,
		WorkloadEntries,
		commonCols.LocalityPods,
		commonCols.SystemNamespaceNetwork,
		opts.Aliaser,
		opts.WorkloadEntriesExclusionLabelKeys,
		opts.PromoteWorkloadEntryAnnotations,
	)

	// init the outputs
	Backends := backendsCollections(logger, ServiceEntries, SelectedWorkloads, selectedWorkloadsIndex, commonCols.SystemNamespaceNetwork, commonCols.KrtOpts, opts.Aliaser)
	Endpoints := endpointsCollection(Backends, SelectedWorkloads, selectedWorkloadsIndex, commonCols.KrtOpts)

	return serviceEntryPlugin{
		logger: logger,

		ServiceEntries:  ServiceEntries,
		WorkloadEntries: WorkloadEntries,

		SelectingServiceEntries: SelectingServiceEntries,
		SelectedWorkloads:       SelectedWorkloads,
		selectedWorkloadsIndex:  selectedWorkloadsIndex,

		Backends:  Backends,
		Endpoints: Endpoints,
	}
}

func filteredServiceEntries(
	ServiceEntries krt.Collection[*networkingclient.ServiceEntry],
	exclusionSelectors []labels.Selector,
) krt.Collection[*networkingclient.ServiceEntry] {
	return krt.NewCollection(ServiceEntries, func(ctx krt.HandlerContext, se *networkingclient.ServiceEntry) **networkingclient.ServiceEntry {
		if serviceEntryIsExcluded(se.GetLabels(), exclusionSelectors) {
			return nil
		}
		return &se
	}, krt.WithName("FilteredServiceEntries"))
}

func (s *serviceEntryPlugin) HasSynced() bool {
	if s == nil {
		return false
	}
	return s.ServiceEntries.HasSynced() &&
		s.WorkloadEntries.HasSynced() &&
		s.SelectedWorkloads.HasSynced() &&
		s.SelectingServiceEntries.HasSynced() &&
		s.Backends.HasSynced() &&
		s.Endpoints.HasSynced()
}

// selectedWorkloads returns a collection of workloads (Pod or WorkloadEntry based)
// that are selected by at least one ServiceEntry.
// It also returns an index that can be used for efficient lookups by ServiceEntry
// of the workloads that are selected. (Key is seSelector.ResourceName()).
func selectedWorkloads(
	ServiceEntries krt.Collection[seSelector],
	WorkloadEntries krt.Collection[*networkingclient.WorkloadEntry],
	Pods krt.Collection[krtcollections.LocalityPod],
	systemNamespaceNetwork krt.Singleton[string],
	aliaser Aliaser,
	weExclusionLabelKeys sets.Set[string],
	promoteAnnotationKeys sets.Set[string],
) (
	krt.Collection[selectedWorkload],
	krt.Index[string, selectedWorkload],
) {
	seNsIndex := krtpkg.UnnamedIndex(ServiceEntries, func(o seSelector) []string {
		namespaces := sets.New(o.GetNamespace())
		if aliaser != nil {
			for _, alias := range aliaser(o.ServiceEntry) {
				if ns := alias.GetNamespace(); ns != "" {
					namespaces.Insert(ns)
				}
			}
		}
		return namespaces.UnsortedList()
	})

	// WorkloadEntries: selection logic and convert to Pod
	selectedWorkloadEntries := krt.NewCollection(WorkloadEntries, func(ctx krt.HandlerContext, we *networkingclient.WorkloadEntry) *selectedWorkload {
		// exclude WEs whose merged label set (metadata + spec) contains any exclusion key.
		// spec.labels takes precedence (matching selectedWorkloadFromEntry), but both
		// sources are checked so an exclusion key in either location is honored.
		if workloadEntryIsExcluded(we.GetLabels(), we.Spec.GetLabels(), weExclusionLabelKeys) {
			return nil
		}

		// find all the SEs that select this we
		// if there are none, we can stop early.
		// Like Istio, select on the metadata and spec labels merged, with metadata winning:
		// a WorkloadEntry may set its labels only in spec.
		selectedByServiceEntries := krt.Fetch(
			ctx,
			ServiceEntries,
			krt.FilterSelectsNonEmpty(workloadEntrySelectionLabels(we.GetLabels(), we.Spec.GetLabels())),
			krt.FilterIndex(seNsIndex, we.GetNamespace()),
		)
		if len(selectedByServiceEntries) == 0 {
			return nil
		}

		workload := selectedWorkloadFromEntry(
			we.GetName(), we.GetNamespace(),
			we.GetObjectMeta().GetLabels(),
			we.GetObjectMeta().GetAnnotations(),
			promoteAnnotationKeys,
			&we.Spec,
			selectedByServiceEntries,
			krtcollections.FetchSystemNamespaceNetwork(ctx, systemNamespaceNetwork),
		)

		return &workload
	}, krt.WithName("ServiceEntrySelectWorkloadEntry"))

	// Pods: selection logic
	selectedPods := krt.NewCollection(Pods, func(ctx krt.HandlerContext, workload krtcollections.LocalityPod) *selectedWorkload {
		serviceEntries := krt.Fetch(
			ctx,
			ServiceEntries,
			krt.FilterSelectsNonEmpty(workload.AugmentedLabels),
			krt.FilterIndex(seNsIndex, workload.Namespace),
		)
		if len(serviceEntries) == 0 {
			return nil
		}
		return &selectedWorkload{
			LocalityPod: workload,
			selectedBy: slices.Map(serviceEntries, func(s seSelector) krt.Named {
				return krt.NewNamed(s)
			}),
			network: workload.AugmentedLabels[label.TopologyNetwork.Name],
		}
	}, krt.WithName("ServiceEntrySelectPod"))

	// consolidate Pods and WorkloadEntries
	allWorkloads := krt.JoinCollection([]krt.Collection[selectedWorkload]{selectedPods, selectedWorkloadEntries}, krt.WithName("ServiceEntrySelectWorkloads"))
	workloadsByServiceEntry := krtpkg.UnnamedIndex(allWorkloads, func(o selectedWorkload) []string {
		return slices.Map(o.selectedBy, func(n krt.Named) string {
			return n.ResourceName()
		})
	})
	return allWorkloads, workloadsByServiceEntry
}

func selectedWorkloadFromEntry(
	name, namespace string,
	metadataLabels map[string]string,
	metadataAnnotations map[string]string,
	promoteAnnotationKeys sets.Set[string],
	weSpec *networking.WorkloadEntry,
	selectedBy []seSelector,
	systemNamespaceNetwork string,
) selectedWorkload {
	labels := workloadEntryEndpointLabels(metadataLabels, weSpec.GetLabels())

	// Promote configured WorkloadEntry metadata annotations into the labels so that
	// endpoint plugins can observe them. This is an opaque string copy; kgateway is
	// agnostic to what the keys mean or how their values are interpreted.
	for key := range promoteAnnotationKeys {
		if v, ok := metadataAnnotations[key]; ok {
			labels[key] = v
		}
	}

	// WorkloadEntry has a field for network, but we should also respect the label.
	network := weSpec.GetNetwork()
	if network == "" && labels[label.TopologyNetwork.Name] != "" {
		network = labels[label.TopologyNetwork.Name]
	}
	// Like Istio, a WorkloadEntry without a network is in the system namespace network,
	// which is also what pods without a network label resolve to.
	if network == "" {
		network = systemNamespaceNetwork
	}

	// we propagate the value to the labels so that endpoint plugins can see it
	if network != "" {
		labels[label.TopologyNetwork.Name] = network
	}

	// TODO inline endpoints don't get correct priority unless we copy
	// the locality into labels; investigate prioritize logic to ensure
	// we rely directly on PodLocality struct
	locality := getLocality(weSpec.GetLocality(), labels)
	if locality.Region != "" {
		labels[corev1.LabelTopologyRegion] = locality.Region
	}
	if locality.Zone != "" {
		labels[corev1.LabelTopologyZone] = locality.Zone
	}
	if locality.Subzone != "" {
		labels[label.TopologySubzone.Name] = locality.Subzone
	}

	return selectedWorkload{
		selectedBy: slices.Map(selectedBy, func(se seSelector) krt.Named {
			return krt.NewNamed(se)
		}),
		LocalityPod: krtcollections.LocalityPod{
			Named: krt.Named{
				Name:      name,
				Namespace: namespace,
			},
			Locality:        locality,
			AugmentedLabels: labels,
			Addresses:       []string{weSpec.GetAddress()},
			// WorkloadEntry / inline endpoints have no pod readiness or termination
			// concept; their health is managed by the remote cluster (e.g. cross-network
			// endpoints), so treat them as ready and never filter them on local pod
			// readiness/termination. Terminating is left at its false zero value.
			Ready: true,
		},

		weight:      weSpec.GetWeight(),
		portMapping: weSpec.GetPorts(),
		network:     network,
	}
}

// A WorkloadEntry has two places to specify labels, metadata and spec, and the two merges
// below resolve a key set in both with different values in opposite ways:
//   - workloadEntrySelectionLabels decides which ServiceEntries select the WorkloadEntry.
//     Metadata wins, as in Istio's WorkloadEntry conversion.
//   - workloadEntryEndpointLabels are the labels on the endpoint built from it, which
//     endpoint plugins and locality read. Spec wins, as kgateway has always done; changing
//     that would change endpoint metadata for existing users.

// workloadEntrySelectionLabels returns a new map with the metadata and spec labels;
// metadata wins on a conflicting key.
func workloadEntrySelectionLabels(metadataLabels, specLabels map[string]string) map[string]string {
	return maps.MergeCopy(specLabels, metadataLabels)
}

// workloadEntryEndpointLabels returns a new map with the metadata and spec labels; spec
// wins on a conflicting key.
func workloadEntryEndpointLabels(metadataLabels, specLabels map[string]string) map[string]string {
	return maps.MergeCopy(metadataLabels, specLabels)
}

// getLocality allows extracting locality from a string field (seen on WorkloadEntry)
// or if that isn't specified, use the standard labels.
func getLocality(locality string, labels map[string]string) ir.PodLocality {
	if locality != "" {
		return parseWorkloadEntryLocality(locality)
	}
	if labels != nil {
		return krtcollections.LocalityFromLabels(labels)
	}
	return ir.PodLocality{}
}

func parseWorkloadEntryLocality(locality string) ir.PodLocality {
	var out ir.PodLocality
	parts := strings.Split(locality, "/")
	if len(parts) > 0 {
		out.Region = parts[0]
	}
	if len(parts) > 1 {
		out.Zone = parts[1]
	}
	if len(parts) > 2 {
		out.Subzone = parts[2]
	}
	return out
}

// serviceEntryIsExcluded returns true if the ServiceEntry metadata labels match any exclusion selector.
func serviceEntryIsExcluded(metadataLabels map[string]string, exclusionSelectors []labels.Selector) bool {
	return collections.MatchesAnyLabelSelector(exclusionSelectors, metadataLabels)
}

// workloadEntryIsExcluded returns true if the merged label set (metadata + spec labels) contains
// any key from the exclusion set. Both sources are checked independently so neither is overlooked.
func workloadEntryIsExcluded(metadataLabels, specLabels map[string]string, exclusionKeys sets.Set[string]) bool {
	for key := range exclusionKeys {
		if _, ok := metadataLabels[key]; ok {
			return true
		}
		if _, ok := specLabels[key]; ok {
			return true
		}
	}
	return false
}

func isDNSServiceEntry(se *networkingclient.ServiceEntry) bool {
	return se.Spec.GetResolution() == networking.ServiceEntry_DNS ||
		se.Spec.GetResolution() == networking.ServiceEntry_DNS_ROUND_ROBIN
}

// endpointSource is where the endpoints of a ServiceEntry's backends come from.
type endpointSource int

const (
	// endpointSourceNone: a STATIC ServiceEntry with neither a workloadSelector nor
	// endpoints has no endpoints.
	endpointSourceNone endpointSource = iota
	// endpointSourceSelector: the Pods and WorkloadEntries that spec.workloadSelector picks.
	endpointSourceSelector
	// endpointSourceInline: spec.endpoints.
	endpointSourceInline
	// endpointSourceHost: a DNS ServiceEntry resolves the backend's own host.
	endpointSourceHost
)

// serviceEntryEndpointSource chooses where a ServiceEntry's endpoints come from, in Istio's
// order: a workloadSelector picks Pods and WorkloadEntries (Istio ignores spec.endpoints
// then; its validation rejects setting both), else spec.endpoints, else, for DNS
// resolution only, the backend's own host.
// The selected workloads are served over EDS for STATIC resolution, and written into the
// cluster's load assignment for DNS resolution, because their addresses can be hostnames.
func serviceEntryEndpointSource(se *networkingclient.ServiceEntry) endpointSource {
	switch {
	case len(se.Spec.GetWorkloadSelector().GetLabels()) > 0:
		return endpointSourceSelector
	case len(se.Spec.GetEndpoints()) > 0:
		return endpointSourceInline
	case isDNSServiceEntry(se):
		return endpointSourceHost
	default:
		return endpointSourceNone
	}
}

// isEDSServiceEntry is true for a STATIC ServiceEntry with a workloadSelector: its selected
// workloads go through EDS.
func isEDSServiceEntry(se *networkingclient.ServiceEntry) bool {
	return se != nil &&
		se.Spec.GetResolution() == networking.ServiceEntry_STATIC &&
		serviceEntryEndpointSource(se) == endpointSourceSelector
}

// inlinesSelectedWorkloads is true for a DNS ServiceEntry with a workloadSelector: its
// selected workloads go into the cluster's load assignment, so its backends carry them.
func inlinesSelectedWorkloads(se *networkingclient.ServiceEntry) bool {
	return isDNSServiceEntry(se) && serviceEntryEndpointSource(se) == endpointSourceSelector
}
