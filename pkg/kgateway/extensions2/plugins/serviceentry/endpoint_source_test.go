package serviceentry

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networking "istio.io/api/networking/v1alpha3"
	networkingclient "istio.io/client-go/pkg/apis/networking/v1"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func TestServiceEntryEndpointSource(t *testing.T) {
	selector := &networking.WorkloadSelector{Labels: map[string]string{"app": "demo"}}
	endpoints := []*networking.WorkloadEntry{{Address: "1.1.1.1"}}
	tests := []struct {
		name       string
		resolution networking.ServiceEntry_Resolution
		selector   *networking.WorkloadSelector
		endpoints  []*networking.WorkloadEntry
		want       endpointSource
		wantEDS    bool
		wantInline bool // inlinesSelectedWorkloads
	}{
		{name: "STATIC selector", resolution: networking.ServiceEntry_STATIC, selector: selector, want: endpointSourceSelector, wantEDS: true},
		{name: "STATIC selector wins over endpoints", resolution: networking.ServiceEntry_STATIC, selector: selector, endpoints: endpoints, want: endpointSourceSelector, wantEDS: true},
		{name: "STATIC endpoints", resolution: networking.ServiceEntry_STATIC, endpoints: endpoints, want: endpointSourceInline},
		{name: "STATIC nothing", resolution: networking.ServiceEntry_STATIC, want: endpointSourceNone},
		{name: "STATIC empty selector", resolution: networking.ServiceEntry_STATIC, selector: &networking.WorkloadSelector{}, want: endpointSourceNone},
		{name: "DNS selector", resolution: networking.ServiceEntry_DNS, selector: selector, want: endpointSourceSelector, wantInline: true},
		{name: "DNS selector wins over endpoints", resolution: networking.ServiceEntry_DNS, selector: selector, endpoints: endpoints, want: endpointSourceSelector, wantInline: true},
		{name: "DNS_ROUND_ROBIN selector", resolution: networking.ServiceEntry_DNS_ROUND_ROBIN, selector: selector, want: endpointSourceSelector, wantInline: true},
		{name: "DNS endpoints", resolution: networking.ServiceEntry_DNS, endpoints: endpoints, want: endpointSourceInline},
		{name: "DNS host", resolution: networking.ServiceEntry_DNS, want: endpointSourceHost},
		{name: "DNS empty selector falls back to host", resolution: networking.ServiceEntry_DNS, selector: &networking.WorkloadSelector{}, want: endpointSourceHost},
		{name: "DNS_ROUND_ROBIN host", resolution: networking.ServiceEntry_DNS_ROUND_ROBIN, want: endpointSourceHost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			se := newTestServiceEntry("se", "se.example.com", nil)
			se.Spec.Resolution = tt.resolution
			se.Spec.WorkloadSelector = tt.selector
			se.Spec.Endpoints = tt.endpoints
			assert.Equal(t, tt.want, serviceEntryEndpointSource(se), "endpoint source")
			assert.Equal(t, tt.wantEDS, isEDSServiceEntry(se), "isEDSServiceEntry")
			assert.Equal(t, tt.wantInline, inlinesSelectedWorkloads(se), "inlinesSelectedWorkloads")
		})
	}
}

func newTestWorkloadEntry(name, address string) *networkingclient.WorkloadEntry {
	return &networkingclient.WorkloadEntry{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
			Labels:    map[string]string{"app": "demo"},
		},
		Spec: networking.WorkloadEntry{Address: address},
	}
}

// A DNS ServiceEntry's selected workloads live in its cluster's load assignment, so adding,
// changing or removing a selected WorkloadEntry must re-emit the backend with new endpoints.
func TestDNSSelectorBackendFollowsWorkloadEntries(t *testing.T) {
	for _, resolution := range []networking.ServiceEntry_Resolution{networking.ServiceEntry_DNS, networking.ServiceEntry_DNS_ROUND_ROBIN} {
		t.Run(resolution.String(), func(t *testing.T) {
			stop := make(chan struct{})
			t.Cleanup(func() { close(stop) })
			opts := krtutil.KrtOptions{Stop: stop}

			se := newTestServiceEntry("app", "app.example.com", nil)
			se.Spec.Resolution = resolution
			se.Spec.WorkloadSelector = &networking.WorkloadSelector{Labels: map[string]string{"app": "demo"}}

			ses := krt.NewStaticCollection[*networkingclient.ServiceEntry](nil, []*networkingclient.ServiceEntry{se}, opts.ToOptions("ses")...)
			wes := krt.NewMutableCollection[*networkingclient.WorkloadEntry](nil, nil, opts.ToOptions("wes")...)
			pods := krt.NewStaticCollection[krtcollections.LocalityPod](nil, nil, opts.ToOptions("pods")...)
			selecting := krt.NewCollection(ses, func(_ krt.HandlerContext, se *networkingclient.ServiceEntry) *seSelector {
				return &seSelector{ServiceEntry: se}
			}, opts.ToOptions("selecting")...)
			selected, selectedIndex := selectedWorkloads(selecting, wes.AsCollection(), pods, nil, HostnameAliaser, nil, nil)
			backends := backendsCollections(slog.Default(), ses, selected, selectedIndex, nil, opts, HostnameAliaser)
			backends.WaitUntilSynced(stop)

			plugin := &serviceEntryPlugin{logger: slog.Default()}
			addresses := func() []string {
				list := backends.List()
				require.Len(t, list, 1)
				return endpointAddresses(plugin.buildInlineEndpoints(list[0], se))
			}
			eventually := func(want []string, msg string) {
				t.Helper()
				assert.EventuallyWithT(t, func(c *assert.CollectT) {
					assert.Equal(c, want, addresses())
				}, 5*time.Second, 10*time.Millisecond, msg)
			}

			// no selected workloads: no endpoints, and never the ServiceEntry's own host
			assert.Empty(t, addresses(), "no WorkloadEntry selected yet")

			wes.UpdateObject(newTestWorkloadEntry("b-we", "vm1.internal.example"))
			eventually([]string{"vm1.internal.example"}, "WorkloadEntry added")

			wes.UpdateObject(newTestWorkloadEntry("b-we", "vm2.internal.example"))
			eventually([]string{"vm2.internal.example"}, "WorkloadEntry address changed")

			wes.UpdateObject(newTestWorkloadEntry("a-we", "1.2.3.4"))
			if resolution == networking.ServiceEntry_DNS_ROUND_ROBIN {
				// one endpoint only: the first workload by namespace and name
				eventually([]string{"1.2.3.4"}, "second WorkloadEntry added")
			} else {
				eventually([]string{"1.2.3.4", "vm2.internal.example"}, "second WorkloadEntry added")
			}

			wes.DeleteObject(krt.GetKey(newTestWorkloadEntry("a-we", "")))
			wes.DeleteObject(krt.GetKey(newTestWorkloadEntry("b-we", "")))
			eventually(nil, "WorkloadEntries removed")
		})
	}
}

// The selected workloads of a DNS ServiceEntry are part of its backend's equality.
func TestServiceEntryBackendIR_ReactsToSelectedWorkloads(t *testing.T) {
	se := newTestServiceEntry("app", "app.example.com", nil)
	workload := func(address string) selectedWorkload {
		return selectedWorkloadFromEntry("we", "default", nil, nil, nil, &networking.WorkloadEntry{Address: address}, nil, "")
	}
	build := func(workloads ...selectedWorkload) *serviceEntryBackendIR {
		return buildServiceEntryBackendObjectIR(se, "app.example.com", 80, "HTTP", nil, "", workloads).ObjIr.(*serviceEntryBackendIR)
	}

	none := build()
	vm1 := build(workload("vm1.internal.example"))
	vm1Again := build(workload("vm1.internal.example"))
	vm2 := build(workload("vm2.internal.example"))

	assert.True(t, vm1.Equals(vm1Again), "the same selected workloads must be equal")
	assert.False(t, vm1.Equals(vm2), "a changed selected workload must NOT be considered equal")
	assert.False(t, none.Equals(vm1), "gaining a selected workload must NOT be considered equal")
	assert.False(t, vm1.Equals(none), "losing a selected workload must NOT be considered equal")
}

// Selected Pods on the DNS path: NotReady and Terminating pods are dropped, and the
// ServiceEntry port's targetPort applies. DNS_ROUND_ROBIN takes the first usable workload,
// skipping workloads that never become an endpoint (not ready, terminating, no address).
func TestDNSSelectorInlineEndpoints(t *testing.T) {
	pod := func(name, ip string, ready, terminating bool) selectedWorkload {
		return selectedWorkload{
			LocalityPod: krtcollections.LocalityPod{
				Named:           krt.Named{Name: name, Namespace: "default"},
				Addresses:       []string{ip},
				AugmentedLabels: map[string]string{"app": "demo"},
				Ready:           ready,
				Terminating:     terminating,
			},
		}
	}
	networkOnly := selectedWorkloadFromEntry("a-network-only", "default", nil, nil, nil,
		&networking.WorkloadEntry{Network: "remote"}, nil, "")
	workloads := []selectedWorkload{
		networkOnly,
		pod("b-not-ready", "10.0.0.1", false, false),
		pod("c-terminating", "10.0.0.2", true, true),
		pod("d-ready", "10.0.0.3", true, false),
		pod("e-ready", "10.0.0.4", true, false),
	}
	sortWorkloads(workloads)

	type addrPort struct {
		address string
		port    uint32
	}
	endpoints := func(resolution networking.ServiceEntry_Resolution) []addrPort {
		se := newTestServiceEntry("app", "app.example.com", nil)
		se.Spec.Resolution = resolution
		se.Spec.WorkloadSelector = &networking.WorkloadSelector{Labels: map[string]string{"app": "demo"}}
		se.Spec.Ports[0].TargetPort = 9898
		be := buildServiceEntryBackendObjectIR(se, "app.example.com", 80, "HTTP", nil, "", workloads)
		eps := (&serviceEntryPlugin{logger: slog.Default()}).buildInlineEndpoints(be, se)
		var out []addrPort
		for _, lbeps := range eps.LbEps {
			for _, ep := range lbeps {
				sock := ep.GetEndpoint().GetAddress().GetSocketAddress()
				out = append(out, addrPort{sock.GetAddress(), sock.GetPortValue()})
			}
		}
		return out
	}

	got := endpoints(networking.ServiceEntry_DNS)
	assert.ElementsMatch(t, []addrPort{{"", 9898}, {"10.0.0.3", 9898}, {"10.0.0.4", 9898}}, got,
		"DNS keeps ready pods (and the network-only workload, for endpoint plugins) at the targetPort")

	got = endpoints(networking.ServiceEntry_DNS_ROUND_ROBIN)
	assert.Equal(t, []addrPort{{"10.0.0.3", 9898}}, got,
		"DNS_ROUND_ROBIN takes the first ready pod with an address")
}

// Selection lets a WorkloadEntry's metadata labels win, as Istio does; the endpoint's labels
// let spec win, as kgateway always has. Keys set in only one place are kept by both.
func TestWorkloadEntryLabelMerges(t *testing.T) {
	metadata := map[string]string{"app": "production", "team": "a"}
	spec := map[string]string{"app": "staging", "version": "v1"}
	assert.Equal(t, map[string]string{"app": "production", "team": "a", "version": "v1"},
		workloadEntrySelectionLabels(metadata, spec), "selection: metadata wins")
	assert.Equal(t, map[string]string{"app": "staging", "team": "a", "version": "v1"},
		workloadEntryEndpointLabels(metadata, spec), "endpoint: spec wins")
	assert.Equal(t, map[string]string{"app": "staging"},
		workloadEntrySelectionLabels(nil, map[string]string{"app": "staging"}), "spec-only labels select")
}
