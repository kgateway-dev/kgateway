package serviceentry

import (
	"context"
	"log/slog"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	"istio.io/api/annotation"
	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/config/schema/gvk"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/slices"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

const dnsClusterExtensionName = "envoy.clusters.dns"

// serviceEntryBackendIR makes the resolved addresses participate in backend
// equality. Addresses can change in Status without bumping generation, so
// without this a status-only update looks unchanged and never reaches the
// static cluster.
type serviceEntryBackendIR struct {
	addresses []string
	// systemNamespaceNetwork is the default network for inline endpoints that
	// don't specify one, inherited from the Istio system namespace.
	systemNamespaceNetwork string
	// selectedWorkloads are the workloads a DNS ServiceEntry's workloadSelector picks,
	// sorted. They go into the cluster's load assignment, so a change to them must
	// re-emit the backend.
	selectedWorkloads []selectedWorkload
}

func (s *serviceEntryBackendIR) Equals(in any) bool {
	other, ok := in.(*serviceEntryBackendIR)
	if !ok {
		return false
	}
	return slices.Equal(s.addresses, other.addresses) &&
		s.systemNamespaceNetwork == other.systemNamespaceNetwork &&
		slices.EqualFunc(s.selectedWorkloads, other.selectedWorkloads, selectedWorkload.Equals)
}

func (s *serviceEntryPlugin) initServiceEntryBackend(ctx context.Context, in ir.BackendObjectIR, out *envoyclusterv3.Cluster) *ir.EndpointsForBackend {
	se, ok := in.Obj.(*networkingclient.ServiceEntry)
	if !ok {
		return nil
	}

	// Only ServiceEntry that uses STATIC resolution with a workloadSelector
	// results in an EDS cluster (see serviceEntryEndpointSource).
	// All other cases should result in envoy STATIC or DNS clusters.
	switch se.Spec.GetResolution() {
	case networking.ServiceEntry_STATIC:
		if !isEDSServiceEntry(se) {
			out.ClusterDiscoveryType = &envoyclusterv3.Cluster_Type{
				Type: envoyclusterv3.Cluster_STATIC,
			}
		}
	case networking.ServiceEntry_DNS:
		out.ClusterDiscoveryType = dnsClusterType(false)
	case networking.ServiceEntry_DNS_ROUND_ROBIN:
		out.ClusterDiscoveryType = dnsClusterType(true)
	}

	var staticEps *ir.EndpointsForBackend
	if isEDSServiceEntry(se) {
		out.ClusterDiscoveryType = &envoyclusterv3.Cluster_Type{
			Type: envoyclusterv3.Cluster_EDS,
		}
		out.EdsClusterConfig = &envoyclusterv3.Cluster_EdsClusterConfig{
			EdsConfig: &envoycorev3.ConfigSource{
				ResourceApiVersion: envoycorev3.ApiVersion_V3,
				ConfigSourceSpecifier: &envoycorev3.ConfigSource_Ads{
					Ads: &envoycorev3.AggregatedConfigSource{},
				},
			},
		}
	} else {
		// STATIC without a workloadSelector, or either kind of DNS, require an inline load assignment

		// compute endpoints from ServiceEntry
		staticEps = s.buildInlineEndpoints(in, se)
		if se.Spec.GetResolution() == networking.ServiceEntry_DNS_ROUND_ROBIN && !hasEndpoints(staticEps) {
			// Envoy rejects a DNS_ROUND_ROBIN (logical DNS) cluster without exactly one
			// endpoint, which would reject the whole cluster update. This happens when a
			// workloadSelector selects nothing yet. Istio drops such a cluster; use a DNS
			// cluster with no hosts instead, which Envoy accepts.
			// Endpoint plugins run later, per client, and can still add, drop or rewrite
			// endpoints; a plugin that changes their count can break this rule again.
			out.ClusterDiscoveryType = dnsClusterType(false)
		}
	}
	return staticEps
}

func dnsClusterType(allAddressesInSingleEndpoint bool) *envoyclusterv3.Cluster_ClusterType {
	return &envoyclusterv3.Cluster_ClusterType{
		ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
			Name: dnsClusterExtensionName,
			TypedConfig: utils.MustMessageToAny(&envoydnsv3.DnsCluster{
				AllAddressesInSingleEndpoint: allAddressesInSingleEndpoint,
			}),
		},
	}
}

func hasEndpoints(eps *ir.EndpointsForBackend) bool {
	if eps == nil {
		return false
	}
	for _, lbeps := range eps.LbEps {
		if len(lbeps) > 0 {
			return true
		}
	}
	return false
}

// backendsCollections produces a one-to-many collection from ServiceEntry into BackendObjectIR.
// For each ServiceEntry, we create hosts*ports BackendObjectIRs.
func backendsCollections(
	logger *slog.Logger,
	ServiceEntries krt.Collection[*networkingclient.ServiceEntry],
	SelectedWorkloads krt.Collection[selectedWorkload],
	selectedWorkloadsIndex krt.Index[string, selectedWorkload],
	systemNamespaceNetwork krt.Singleton[string],
	krtOpts krtutil.KrtOptions,
	aliaser Aliaser,
) krt.Collection[ir.BackendObjectIR] {
	return krt.NewManyCollection(ServiceEntries, func(ctx krt.HandlerContext, se *networkingclient.ServiceEntry) []ir.BackendObjectIR {
		// passthrough not supported here
		if se.Spec.GetResolution() == networking.ServiceEntry_NONE {
			logger.Debug("skipping ServiceEntry with resolution: NONE", "name", se.GetName(), "namespace", se.GetNamespace())
			return nil
		}

		logger.Debug("converting ServiceEntry to Upstream", "name", se.GetName(), "namespace", se.GetNamespace())
		var out []ir.BackendObjectIR
		var network string
		if serviceEntryEndpointSource(se) == endpointSourceInline {
			// only inline endpoints need it; selected workloads resolve their own network
			network = krtcollections.FetchSystemNamespaceNetwork(ctx, systemNamespaceNetwork)
		}
		var selected []selectedWorkload
		if inlinesSelectedWorkloads(se) {
			// A DNS cluster carries its endpoints, so fetch them here: a change to a selected
			// Pod or WorkloadEntry then re-emits the backends.
			selected = krt.Fetch(ctx, SelectedWorkloads, krt.FilterIndex(selectedWorkloadsIndex, serviceEntryKey(se)))
			sortWorkloads(selected)
		}

		seen := make(map[string]struct{}, len(se.Spec.GetHosts()))
		for _, hostname := range se.Spec.GetHosts() {
			// a host listed twice is still one service
			if _, dup := seen[hostname]; dup {
				continue
			}
			seen[hostname] = struct{}{}
			for _, svcPort := range se.Spec.GetPorts() {
				out = append(out, buildServiceEntryBackendObjectIR(
					se,
					hostname,
					int32(svcPort.GetNumber()), //nolint:gosec // G115: ServiceEntry port numbers are always valid port range (1-65535)
					svcPort.GetProtocol(),
					aliaser,
					network,
					selected,
				))
			}
		}

		return out
	}, krtOpts.ToOptions("ServiceEntryBackends")...)
}

func BuildServiceEntryBackendObjectIR(
	se *networkingclient.ServiceEntry,
	hostname string,
	svcPort int32,
	svcProtocol string,
	aliaser Aliaser,
	systemNamespaceNetwork string,
) ir.BackendObjectIR {
	return buildServiceEntryBackendObjectIR(se, hostname, svcPort, svcProtocol, aliaser, systemNamespaceNetwork, nil)
}

func buildServiceEntryBackendObjectIR(
	se *networkingclient.ServiceEntry,
	hostname string,
	svcPort int32,
	svcProtocol string,
	aliaser Aliaser,
	systemNamespaceNetwork string,
	selectedWorkloads []selectedWorkload,
) ir.BackendObjectIR {
	objSrc := ir.ObjectSource{
		Group:     gvk.ServiceEntry.Group,
		Kind:      gvk.ServiceEntry.Kind,
		Namespace: se.GetNamespace(),
		Name:      se.GetName(),
	}
	// TODO hostname as extraKey here is a hack so we don't have key conflicts in krt since we
	// build per-hostname backends; since getBackend tries to use krt-key by
	// default, it will never find ServiceEntry, so we "alias" ServiceEntry to ServiceEntry
	// to get the ref-index-based logic instead of the krt-key based lookup.
	backend := ir.NewBackendObjectIR(objSrc, svcPort, hostname, BackendClusterPrefix)
	backend.AppProtocol = ir.ParseAppProtocol(new(svcProtocol))
	backend.CanonicalHostname = hostname
	backend.Obj = se
	// Carry resolved addresses so a status-only VIP update re-emits the backend.
	backend.ObjIr = &serviceEntryBackendIR{
		addresses:              ServiceEntryAddresses(se),
		systemNamespaceNetwork: systemNamespaceNetwork,
		selectedWorkloads:      selectedWorkloads,
	}

	// include ourselves as alias to fix issues with one-to-many se-to-backend
	backend.Aliases = append([]ir.ObjectSource{objSrc}, seHost{se: se, host: hostname}.aliases(aliaser)...)

	// We support specifying the Istio traffic distribution in the annotations of the ServicEntry.
	if val, ok := se.Annotations[annotation.NetworkingTrafficDistribution.Name]; ok {
		backend.TrafficDistribution = wellknown.ParseTrafficDistribution(val)
	}

	// Parse common annotations
	ir.ParseObjectAnnotations(&backend, se)

	backend.AttachedPolicies = ir.AttachedPolicies{}
	return backend
}
