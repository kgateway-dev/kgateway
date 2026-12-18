package serviceentry

import (
	"cmp"
	"fmt"
	"net"
	"slices"

	"google.golang.org/protobuf/types/known/wrapperspb"
	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/kube/krt"

	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// buildInlineEndpoints creates a static EndpointsForBackend for a non-EDS ServiceEntry backend
// from the endpoint source that serviceEntryEndpointSource chooses.
func (s *serviceEntryPlugin) buildInlineEndpoints(be ir.BackendObjectIR, se *networkingclient.ServiceEntry) *ir.EndpointsForBackend {
	seIR, ok := be.ObjIr.(*serviceEntryBackendIR)
	if !ok {
		seIR = &serviceEntryBackendIR{}
	}
	var inlineWorkloads []selectedWorkload
	switch serviceEntryEndpointSource(se) {
	case endpointSourceSelector:
		inlineWorkloads = seIR.selectedWorkloads
		if se.Spec.GetResolution() == networking.ServiceEntry_DNS_ROUND_ROBIN {
			// Envoy accepts exactly one endpoint in a DNS_ROUND_ROBIN (logical DNS) cluster,
			// so we use the first usable selected workload. This is our own rule: Istio's
			// validation only limits a DNS_ROUND_ROBIN ServiceEntry to one inline endpoint.
			inlineWorkloads = firstUsableWorkload(inlineWorkloads)
		}
	case endpointSourceInline:
		for i, e := range se.Spec.GetEndpoints() {
			converted := selectedWorkloadFromEntry(
				fmt.Sprintf("%s-endpoints-%d", se.Name, i), // synthetic name
				se.Namespace, // inherit se namespace
				nil,          // no metadata labels to inherit
				nil,          // no metadata annotations to promote
				nil,          // no annotation keys to promote
				e,
				nil, // not in krt, don't need selectedBy
				seIR.systemNamespaceNetwork,
			)
			inlineWorkloads = append(inlineWorkloads, converted)
		}
	case endpointSourceHost:
		// Each host has its own backend, so resolve only this backend's host.
		// https://istio.io/latest/docs/reference/config/networking/service-entry/#ServiceEntry-Resolution
		inlineWorkloads = []selectedWorkload{seHost{se: se, host: be.CanonicalHostname}.hostWorkload()}
	case endpointSourceNone:
	}

	endpointsForBackend := endpointsFromWorkloads(se, be, inlineWorkloads)
	if endpointsForBackend == nil {
		// this is pretty much impossible, but `ir.NewEndpointsForBackend(be)`
		// returns a pointer, so this is for safety
		s.logger.Error("unresolved endpoints for ServiceEntry", "resource_ref", krt.NewNamed(se).ResourceName())
		return nil
	}

	// Set the traffic distribution for the endpoints based on the one specified in the backend
	endpointsForBackend.TrafficDistribution = be.TrafficDistribution

	return endpointsForBackend
}

func endpointsCollection(
	Backends krt.Collection[ir.BackendObjectIR],
	SelectedWorkloads krt.Collection[selectedWorkload],
	selectedWorkloadsIndex krt.Index[string, selectedWorkload],
	krtOpts krtutil.KrtOptions,
) krt.Collection[ir.EndpointsForBackend] {
	return krt.NewCollection(
		Backends,
		func(ctx krt.HandlerContext, be ir.BackendObjectIR) *ir.EndpointsForBackend {
			se, ok := be.Obj.(*networkingclient.ServiceEntry)
			if !ok {
				return nil
			}
			if !isEDSServiceEntry(se) {
				return nil
			}
			// An index lookup returns workloads in no particular order, and
			// endpointsFromWorkloads keeps that order within each locality.
			// Sort by key so the endpoint order is the same on every recompute.
			workloads := krt.FetchSorted(ctx, SelectedWorkloads, krt.FilterIndex(selectedWorkloadsIndex, serviceEntryKey(se)))

			return endpointsFromWorkloads(se, be, workloads)
		},
		krtOpts.ToOptions("ServiceEntryEndpoints")...,
	)
}

// sortWorkloads orders workloads by namespace, name and address, so that the load
// assignment built from them is stable.
func sortWorkloads(workloads []selectedWorkload) {
	slices.SortStableFunc(workloads, func(a, b selectedWorkload) int {
		return cmp.Or(
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Address(), b.Address()),
		)
	})
}

// firstUsableWorkload returns the first workload that ends up as an endpoint: ready, not
// terminating, and with an address. A workload with only a network and no address is
// skipped, because the endpoint filter drops it later and the cluster would be left with
// no endpoint.
func firstUsableWorkload(workloads []selectedWorkload) []selectedWorkload {
	for _, w := range workloads {
		if w.Ready && !w.Terminating && w.Address() != "" {
			return []selectedWorkload{w}
		}
	}
	return nil
}

// endpointsFromWorkloads converts a group of SelectedWorkloads into
// ir.EndpointsForBackend in the context of a single ServiceEntry backend.
// We use selectedWorkload as the input because:
// 1. It lets us re-use code for both Pod and WorkloadEntry
// 2. We can easily construct synthetic selectedWorkload for inline endpoints on a ServiceEntry
func endpointsFromWorkloads(
	se *networkingclient.ServiceEntry,
	be ir.BackendObjectIR,
	workloads []selectedWorkload,
) *ir.EndpointsForBackend {
	if len(workloads) == 0 {
		return ir.NewEndpointsForBackend(be)
	}

	// this should never miss, we only call buildInlineCLA using BackendObjectIR
	// generated from the ServiceEntry iteself
	var servicePort *networking.ServicePort
	backendPort := be.GetPort()
	for _, sp := range se.Spec.GetPorts() {
		if int32(sp.GetNumber()) == backendPort { //nolint:gosec // G115: ServiceEntry port numbers are always valid port range (1-65535)
			servicePort = sp
			break
		}
	}

	seTargetPort := backendPort
	if sePortTargetPort := servicePort.GetTargetPort(); sePortTargetPort > 0 {
		seTargetPort = int32(sePortTargetPort) //nolint:gosec // G115: ServiceEntry target port numbers are always valid port range (1-65535)
	}

	eps := ir.NewEndpointsForBackend(be)
	for _, workload := range workloads {
		// Skip NotReady or Terminating pod-backed workloads so that ingress (and any
		// other ServiceEntry consumer) does not send traffic to pods that Kubernetes
		// has marked NotReady or has begun draining (a deletionTimestamp is set). This
		// mirrors the EndpointSlice-based Service path, which skips endpoints whose
		// Ready condition is not true (terminating endpoints included), and lets
		// locality failover promote endpoints in a peer cluster when all local pods
		// are NotReady or terminating. A terminating pod keeps its Ready condition True
		// through its grace period, so Terminating must be checked separately from
		// Ready. WorkloadEntry and inline endpoints set Ready=true, Terminating=false.
		if !workload.Ready || workload.Terminating {
			continue
		}

		address := workload.Address()

		// for static, it must be an IP
		// for DNS it can be IP or hostname
		if se.Spec.GetResolution() == networking.ServiceEntry_STATIC {
			// allow empty address workloads that have a network specificed
			// so that endpoint plugins can process them.
			// if they reach the ClusterLoadAssignment generation code with no
			// address (post-plugins) then we will filter them there
			if net.ParseIP(address) == nil && workload.network == "" {
				continue
			}
		}

		// respect target ports on the WorkloadEntry
		epPort := workload.mapPort(servicePort.GetName(), seTargetPort)

		// only MESH_INTERNAL can use auto mTLS
		allowAutoMTLS := se.Spec.GetLocation() == networking.ServiceEntry_MESH_INTERNAL

		ep := ir.EndpointWithMd{
			LbEndpoint: krtcollections.CreateLBEndpoint(address, uint32(epPort), workload.AugmentedLabels, allowAutoMTLS), //nolint:gosec // G115: epPort is derived from valid port numbers
			EndpointMd: ir.EndpointMetadata{
				Labels: workload.AugmentedLabels,
			},
		}
		if workload.weight > 0 {
			ep.LbEndpoint.LoadBalancingWeight = &wrapperspb.UInt32Value{Value: workload.weight}
		}
		eps.Add(workload.Locality, ep)
	}
	return eps
}
