package krtcollections

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	"istio.io/istio/pkg/test"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
	pluginutils "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/utils"
)

var (
	svcGk = schema.GroupKind{
		Group: corev1.GroupName,
		Kind:  "Service",
	}
	backendGk = schema.GroupKind{
		Group: wellknown.BackendGVK.Group,
		Kind:  wellknown.BackendGVK.Kind,
	}
)

func backends(refNs string) []any {
	return []any{
		httpRouteWithSvcBackendRef(refNs),
		tcpRouteWithBackendRef(refNs),
	}
}

func TestGetBackendSameNamespace(t *testing.T) {
	for _, backend := range backends("") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := []any{svc("")}
			// Finally add the route itself and translate it
			inputs = append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)
			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err != nil {
				t.Fatalf("backend has error %v", backends[0].Err)
			}
			if backends[0].BackendObject.GetName() != "foo" {
				t.Fatalf("backend incorrect name")
			}
			if backends[0].BackendObject.GetNamespace() != "default" {
				t.Fatalf("backend incorrect ns")
			}
		})
	}
}

func TestRoutesFor(t *testing.T) {
	parentStatus := []gwv1.RouteParentStatus{{
		ControllerName: gwv1.GatewayController(wellknown.DefaultGatewayControllerName),
		ParentRef: gwv1.ParentReference{
			Name: "example-gateway",
		},
	}}

	routes := preRouteIndex(t, []any{
		&gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: "http-route", Namespace: "default"},
			Spec: gwv1.HTTPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{{
						Name: "example-gateway",
					}},
				},
			},
			Status: gwv1.HTTPRouteStatus{
				RouteStatus: gwv1.RouteStatus{Parents: parentStatus},
			},
		},
		&gwv1.GRPCRoute{
			ObjectMeta: metav1.ObjectMeta{Name: "grpc-route", Namespace: "default"},
			Spec: gwv1.GRPCRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{{
						Name: "example-gateway",
					}},
				},
			},
			Status: gwv1.GRPCRouteStatus{
				RouteStatus: gwv1.RouteStatus{Parents: parentStatus},
			},
		},
	})

	nns := types.NamespacedName{Namespace: "default", Name: "example-gateway"}
	group := wellknown.GatewayGVK.Group
	kind := wellknown.GatewayGVK.Kind

	rts := routes.RoutesFor(krt.TestingDummyContext{}, nns, group, kind)
	require.Len(t, rts, 2)
}

func TestGetBackendDifNsWithRefGrant(t *testing.T) {
	for _, backend := range backends("default2") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := []any{svc("default2"), refGrant()}
			// Add the route under test and translate it
			inputs = append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)
			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err != nil {
				t.Fatalf("backend has error %v", backends[0].Err)
			}
			if backends[0].BackendObject.GetName() != "foo" {
				t.Fatalf("backend incorrect name")
			}
			if backends[0].BackendObject.GetNamespace() != "default2" {
				t.Fatalf("backend incorrect ns")
			}
		})
	}
}

func TestFailWithNotFoundIfWeHaveRefGrant(t *testing.T) {
	inputs := []any{
		refGrant(),
	}

	for _, backend := range backends("default2") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)

			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err == nil {
				t.Fatalf("expected backend error")
			}
			if !strings.Contains(backends[0].Err.Error(), "not found") {
				t.Fatalf("expected not found error. found: %v", backends[0].Err)
			}
		})
	}
}

func TestFailWitWithRefGrantAndWrongFrom(t *testing.T) {
	rg := refGrant()
	rg.Spec.From[0].Kind = gwv1.Kind("NotARoute")
	rg.Spec.From[1].Kind = gwv1.Kind("NotARoute")

	inputs := []any{
		rg,
	}
	for _, backend := range backends("default2") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)

			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err == nil {
				t.Fatalf("expected backend error")
			}
			if !strings.Contains(backends[0].Err.Error(), "missing reference grant") {
				t.Fatalf("expected not found error %v", backends[0].Err)
			}
		})
	}
}

func TestFailWithNoRefGrant(t *testing.T) {
	inputs := []any{
		svc("default2"),
	}

	for _, backend := range backends("default2") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)
			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err == nil {
				t.Fatalf("expected backend error")
			}
			if !strings.Contains(backends[0].Err.Error(), "missing reference grant") {
				t.Fatalf("expected not found error %v", backends[0].Err)
			}
		})
	}
}

func TestFailWithWrongNs(t *testing.T) {
	inputs := []any{
		svc("default3"),
		refGrant(),
	}
	for _, backend := range backends("default3") {
		t.Run(fmt.Sprintf("backend %T", backend), func(t *testing.T) {
			inputs := append(inputs, backend)
			ir := translateRoute(t, inputs)
			if ir == nil {
				t.Fatalf("expected ir")
			}
			backends := getBackends(ir)
			if backends == nil {
				t.Fatalf("expected backends")
			}
			if backends[0].Err == nil {
				t.Fatalf("expected backend error %v", backends[0])
			}
			if !strings.Contains(backends[0].Err.Error(), "missing reference grant") {
				t.Fatalf("expected not found error %v", backends[0].Err)
			}
		})
	}
}

func TestBackendPortNotAllowed(t *testing.T) {
	cases := []struct {
		name        string
		backendNs   string
		refGrant    *gwv1b1.ReferenceGrant
		expectError bool
	}{
		{
			name:        "same namespace with port",
			backendNs:   "",
			refGrant:    nil,
			expectError: true,
		},
		{
			name:        "cross namespace with port and ref grant",
			backendNs:   "default2",
			refGrant:    refGrantWithBackend(),
			expectError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Determine the actual namespace for the backend
			backendNs := tc.backendNs
			if backendNs == "" {
				backendNs = "default"
			}

			inputs := []any{
				backend(backendNs),
			}
			if tc.refGrant != nil {
				inputs = append(inputs, tc.refGrant)
			}

			// Create HTTPRoute with Backend reference with port (this should always fail)
			portVal := gwv1.PortNumber(8080)
			route := httpRouteWithBackendRef("test-backend", tc.backendNs, &portVal)
			inputs = append(inputs, route)

			ir := translateRoute(t, inputs)
			require.NotNil(t, ir)
			b := getBackends(ir)[0]

			require.Error(t, b.Err)
			assert.Contains(t, b.Err.Error(), (&BackendPortNotAllowedError{BackendName: "test-backend"}).Error())
		})
	}
}

func svc(ns string) *corev1.Service {
	if ns == "" {
		ns = "default"
	}
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: ns,
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{
					Port: 8080,
				},
			},
		},
	}
}

func refGrant() *gwv1b1.ReferenceGrant {
	return &gwv1b1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default2",
			Name:      "foo",
		},
		Spec: gwv1b1.ReferenceGrantSpec{
			From: []gwv1b1.ReferenceGrantFrom{
				{
					Group:     gwv1.Group("gateway.networking.k8s.io"),
					Kind:      gwv1.Kind("HTTPRoute"),
					Namespace: gwv1.Namespace("default"),
				},
				{
					Group:     gwv1.Group("gateway.networking.k8s.io"),
					Kind:      gwv1.Kind("TCPRoute"),
					Namespace: gwv1.Namespace("default"),
				},
			},
			To: []gwv1b1.ReferenceGrantTo{
				{
					Group: gwv1.Group("core"),
					Kind:  gwv1.Kind("Service"),
				},
			},
		},
	}
}

// Helper that creates a ReferenceGrant for Backend resources
func refGrantWithBackend() *gwv1b1.ReferenceGrant {
	return &gwv1b1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default2",
			Name:      "backend-ref-grant",
		},
		Spec: gwv1b1.ReferenceGrantSpec{
			From: []gwv1b1.ReferenceGrantFrom{
				{
					Group:     gwv1.Group("gateway.networking.k8s.io"),
					Kind:      gwv1.Kind("HTTPRoute"),
					Namespace: gwv1.Namespace("default"),
				},
			},
			To: []gwv1b1.ReferenceGrantTo{
				{
					Group: gwv1.Group(wellknown.BackendGVK.Group),
					Kind:  gwv1.Kind(wellknown.BackendGVK.Kind),
				},
			},
		},
	}
}

// Helper that creates a Backend resource
func backend(ns string) *kgateway.Backend {
	if ns == "" {
		ns = "default"
	}
	return &kgateway.Backend{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backend",
			Namespace: ns,
		},
		Spec: kgateway.BackendSpec{
			Type: new(kgateway.BackendTypeStatic),
			Static: &kgateway.StaticBackend{
				Hosts: []kgateway.Host{
					{
						Host: "1.2.3.4",
						Port: gwv1.PortNumber(8080),
					},
				},
			},
		},
	}
}

// Helper that creates an HTTPRoute with a Backend reference
func httpRouteWithBackendRef(refN, refNs string, port *gwv1.PortNumber) *gwv1.HTTPRoute {
	var ns *gwv1.Namespace
	if refNs != "" {
		n := gwv1.Namespace(refNs)
		ns = &n
	}
	return &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "httproute",
			Namespace: "default",
		},
		Spec: gwv1.HTTPRouteSpec{
			Rules: []gwv1.HTTPRouteRule{
				{
					BackendRefs: []gwv1.HTTPBackendRef{
						{
							BackendRef: gwv1.BackendRef{
								BackendObjectReference: gwv1.BackendObjectReference{
									Group:     new(gwv1.Group(wellknown.BackendGVK.Group)),
									Kind:      new(gwv1.Kind(wellknown.BackendGVK.Kind)),
									Name:      gwv1.ObjectName(refN),
									Namespace: ns,
									Port:      port,
								},
							},
						},
					},
				},
			},
		},
	}
}

func k8sSvcUpstreams(services krt.Collection[*corev1.Service]) krt.Collection[ir.BackendObjectIR] {
	return krt.NewManyCollection(services, func(kctx krt.HandlerContext, svc *corev1.Service) []ir.BackendObjectIR {
		uss := []ir.BackendObjectIR{}

		for _, port := range svc.Spec.Ports {
			backend := ir.NewBackendObjectIR(ir.ObjectSource{
				Kind:      svcGk.Kind,
				Group:     svcGk.Group,
				Namespace: svc.Namespace,
				Name:      svc.Name,
			}, port.Port, "", "")
			backend.Obj = svc
			uss = append(uss, backend)
		}
		return uss
	})
}

func backendUpstreams(backendCol krt.Collection[*kgateway.Backend]) krt.Collection[ir.BackendObjectIR] {
	return krt.NewCollection(backendCol, func(kctx krt.HandlerContext, backend *kgateway.Backend) *ir.BackendObjectIR {
		// Create a BackendObjectIR IR representation from the given Backend. Like the
		// Backend plugin, register it at port 0: a backendRef to a Backend carries no
		// port, so the lookup key must not include one.
		backendIR := ir.NewBackendObjectIR(ir.ObjectSource{
			Kind:      backendGk.Kind,
			Group:     backendGk.Group,
			Namespace: backend.Namespace,
			Name:      backend.Name,
		}, 0, "", "")
		backendIR.Obj = backend
		if kinds, ok := backend.Labels[supportedRouteKindsLabel]; ok {
			for kind := range strings.SplitSeq(kinds, ",") {
				backendIR.SupportedRouteKinds = append(backendIR.SupportedRouteKinds, schema.GroupKind{Group: gwv1.GroupName, Kind: kind})
			}
		}
		return &backendIR
	})
}

func httpRouteWithSvcBackendRef(refNs string) *gwv1.HTTPRoute {
	var ns *gwv1.Namespace
	if refNs != "" {
		n := gwv1.Namespace(refNs)
		ns = &n
	}
	var port gwv1.PortNumber = 8080
	return &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "httproute",
			Namespace: "default",
		},
		Spec: gwv1.HTTPRouteSpec{
			Rules: []gwv1.HTTPRouteRule{
				{
					BackendRefs: []gwv1.HTTPBackendRef{
						{
							BackendRef: gwv1.BackendRef{
								BackendObjectReference: gwv1.BackendObjectReference{
									Name:      gwv1.ObjectName("foo"),
									Namespace: ns,
									Port:      &port,
								},
							},
						},
					},
				},
			},
		},
	}
}

func tcpRouteWithBackendRef(refNs string) *gwv1a2.TCPRoute {
	var ns *gwv1.Namespace
	if refNs != "" {
		n := gwv1.Namespace(refNs)
		ns = &n
	}
	var port gwv1.PortNumber = 8080
	return &gwv1a2.TCPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tcproute",
			Namespace: "default",
		},
		Spec: gwv1a2.TCPRouteSpec{
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      gwv1.ObjectName("foo"),
								Namespace: ns,
								Port:      &port,
							},
						},
					},
				},
			},
		},
	}
}

func preRouteIndex(t test.Failer, inputs []any) *RoutesIndex {
	mock := krttest.NewMock(t, inputs)
	services := krttest.GetMockCollection[*corev1.Service](mock)
	policyCol := krttest.GetMockCollection[ir.PolicyWrapper](mock)

	policies := NewPolicyIndex(
		krtutil.KrtOptions{},
		sdk.ContributesPolicies{
			wellknown.TrafficPolicyGVK.GroupKind(): {
				Policies: policyCol,
			},
		},
		apisettings.Settings{},
	)
	refgrants := NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
	upstreams := NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	upstreams.AddBackends(svcGk, k8sSvcUpstreams(services))
	backends := krttest.GetMockCollection[*kgateway.Backend](mock)
	upstreams.AddBackends(backendGk, backendUpstreams(backends))

	httproutes := krttest.GetMockCollection[*gwv1.HTTPRoute](mock)
	tcpproutes := krttest.GetMockCollection[*gwv1a2.TCPRoute](mock)
	tlsroutes := krttest.GetMockCollection[*gwv1a2.TLSRoute](mock)
	grpcroutes := krttest.GetMockCollection[*gwv1.GRPCRoute](mock)
	rtidx := NewRoutesIndex(krtutil.KrtOptions{}, httproutes, grpcroutes, tcpproutes, tlsroutes, policies, upstreams, refgrants, apisettings.Settings{})
	services.WaitUntilSynced(nil)
	backends.WaitUntilSynced(nil)
	policyCol.WaitUntilSynced(nil)
	for !rtidx.HasSynced() || !upstreams.HasSynced() || !refgrants.HasSynced() || !policyCol.HasSynced() {
		time.Sleep(time.Second / 10)
	}
	return rtidx
}

func getBackends(r ir.Route) []ir.BackendRefIR {
	if r == nil {
		return nil
	}
	switch r := r.(type) {
	case *ir.HttpRouteIR:
		var ret []ir.BackendRefIR
		for _, r := range r.Rules[0].Backends {
			ret = append(ret, *r.Backend)
		}
		return ret
	case *ir.TcpRouteIR:
		return r.Backends
	}
	panic("should not get here")
}

func translateRoute(t *testing.T, inputs []any) ir.Route {
	rtidx := preRouteIndex(t, inputs)
	tcpGk := schema.GroupKind{
		Group: gwv1a2.GroupName,
		Kind:  "TCPRoute",
	}
	if t := rtidx.Fetch(krt.TestingDummyContext{}, tcpGk, "default", "tcproute"); t != nil {
		return t.Route
	}

	h := rtidx.FetchHttp(krt.TestingDummyContext{}, "default", "httproute")
	if h == nil {
		// do this nil check so we don't return a typed nil
		return nil
	}
	return h
}

type fakePolicyIR struct{}

func (f fakePolicyIR) CreationTime() time.Time {
	return metav1.Now().Time
}

func (f fakePolicyIR) Equals(_ any) bool {
	return false
}

type routeSelection string

const (
	onePolicyPerRoute routeSelection = "onePolicyPerRoute"

	allPoliciesPerRoute routeSelection = "allPoliciesPerRoute"
)

// BenchmarkPolicyAttachment is a benchmark to test the performance of policy attachment
// with TargetRef.Name and TargetRef.LabelSelector for different scenarios.
func BenchmarkPolicyAttachment(b *testing.B) {
	tests := []struct {
		routes                   int
		policies                 int
		byLabel                  bool
		selectionPolicy          routeSelection
		randN                    int
		expectedPoliciesPerRoute int
	}{
		{routes: 1000, policies: 1000, byLabel: false, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 1000, policies: 1000, byLabel: true, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 5000, policies: 5000, byLabel: false, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 5000, policies: 5000, byLabel: true, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 10000, policies: 10000, byLabel: false, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 10000, policies: 10000, byLabel: true, selectionPolicy: onePolicyPerRoute, expectedPoliciesPerRoute: 1},
		{routes: 1, policies: 10000, byLabel: false, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
		{routes: 1, policies: 10000, byLabel: true, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
		{routes: 10, policies: 10000, byLabel: false, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
		{routes: 10, policies: 10000, byLabel: true, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
		{routes: 1000, policies: 10000, byLabel: false, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
		{routes: 1000, policies: 10000, byLabel: true, selectionPolicy: allPoliciesPerRoute, expectedPoliciesPerRoute: 10000},
	}

	for _, tc := range tests {
		b.Run(fmt.Sprintf("routes=%d,policies=%d,byLabel=%t,selectionPolicy=%s,randN=%d", tc.routes, tc.policies, tc.byLabel, tc.selectionPolicy, tc.randN), func(b *testing.B) {
			r := require.New(b)
			if tc.selectionPolicy == onePolicyPerRoute {
				r.Equal(tc.routes, tc.policies)
			}

			total := tc.routes + tc.policies
			inputs := make([]any, 0, total)
			var routeLabels map[string]string
			if tc.byLabel {
				routeLabels = map[string]string{"k1": "v1", "k2": "v2", "k3": "v3", "k4": "v4", "k5": "v5"}
			}
			for i := range tc.routes {
				routeLabels := maps.Clone(routeLabels)
				if tc.byLabel {
					routeLabels[strconv.Itoa(i)] = "yes"
				}
				inputs = append(inputs, &gwv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "httproute-" + strconv.Itoa(i),
						Namespace: "default",
						Labels:    routeLabels,
					},
					Spec: gwv1.HTTPRouteSpec{
						Rules: []gwv1.HTTPRouteRule{
							{
								BackendRefs: []gwv1.HTTPBackendRef{
									{
										BackendRef: gwv1.BackendRef{
											BackendObjectReference: gwv1.BackendObjectReference{
												Name: gwv1.ObjectName("foo"),
												Port: new(gwv1.PortNumber(8080)),
											},
										},
									},
								},
							},
						},
					},
				})
			}

			for i := range tc.policies {
				routeLabels := maps.Clone(routeLabels)
				p := ir.PolicyWrapper{
					ObjectSource: ir.ObjectSource{
						Group:     wellknown.TrafficPolicyGVK.Group,
						Kind:      wellknown.TrafficPolicyGVK.Kind,
						Namespace: "default",
						Name:      "policy-" + strconv.Itoa(i),
					},
					Policy:   &kgateway.TrafficPolicy{},
					PolicyIR: fakePolicyIR{},
				}
				if tc.byLabel {
					switch tc.selectionPolicy {
					case onePolicyPerRoute:
						routeLabels[strconv.Itoa(i)] = "yes"
					case allPoliciesPerRoute:
					}
					p.TargetRefs = []ir.PolicyRef{
						{
							Group:       "gateway.networking.k8s.io",
							Kind:        "HTTPRoute",
							MatchLabels: routeLabels,
						},
					}
				} else {
					switch tc.selectionPolicy {
					case onePolicyPerRoute:
						p.TargetRefs = []ir.PolicyRef{
							{
								Group: "gateway.networking.k8s.io",
								Kind:  "HTTPRoute",
								Name:  "httproute-" + strconv.Itoa(i),
							},
						}
					case allPoliciesPerRoute:
						p.TargetRefs = make([]ir.PolicyRef, 0, tc.routes)
						for r := range tc.routes {
							p.TargetRefs = append(p.TargetRefs, ir.PolicyRef{
								Group: "gateway.networking.k8s.io",
								Kind:  "HTTPRoute",
								Name:  "httproute-" + strconv.Itoa(r),
							})
						}
					}
				}
				inputs = append(inputs, p)
			}

			a := assert.New(b)
			for b.Loop() {
				rtidx := preRouteIndex(b, inputs)
				firstRoute := "httproute-0"
				lastRoute := "httproute-" + strconv.Itoa(tc.routes-1)

				for _, route := range []string{firstRoute, lastRoute} {
					h := rtidx.FetchHttp(krt.TestingDummyContext{}, "default", route)
					a.NotNil(h)
					a.Len(h.AttachedPolicies.Policies, 1)
					a.Len(h.AttachedPolicies.Policies[wellknown.TrafficPolicyGVK.GroupKind()], tc.expectedPoliciesPerRoute)
				}
			}
		})
	}
}

func TestToAttachedPoliciesEmpty(t *testing.T) {
	assert.Nil(t, ToAttachedPolicies(nil).Policies, "no policies should not allocate a map")

	var merged ir.AttachedPolicies
	merged.Append(ToAttachedPolicies(nil), ToAttachedPolicies(nil))
	assert.Nil(t, merged.Policies, "appending empty attachments should not allocate a map")

	gk := schema.GroupKind{Group: "g", Kind: "K"}
	merged.Append(ToAttachedPolicies([]ir.PolicyAtt{{GroupKind: gk}, {GroupKind: gk}}))
	assert.Len(t, merged.Policies[gk], 2, "policies should still be grouped by kind")
}

func TestTargetSelectors(t *testing.T) {
	routeGroup := gwv1.GroupVersion.Group

	newRoute := func(labels map[string]string) *gwv1.HTTPRoute {
		return &gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "httproute",
				Namespace: "default",
				Labels:    labels,
			},
		}
	}

	newTrafficPolicy := func(targetRefs []ir.PolicyRef) ir.PolicyWrapper {
		return ir.PolicyWrapper{
			ObjectSource: ir.ObjectSource{
				Group:     wellknown.TrafficPolicyGVK.Group,
				Kind:      wellknown.TrafficPolicyGVK.Kind,
				Namespace: "default",
				Name:      "policy",
			},
			Policy:     &kgateway.TrafficPolicy{},
			PolicyIR:   fakePolicyIR{},
			TargetRefs: targetRefs,
		}
	}

	routeCases := []struct {
		name           string
		routeLabels    map[string]string
		targetRefs     []ir.PolicyRef
		expectedPolicy int
	}{
		{
			name:           "empty_selector_matches_labeled_route",
			routeLabels:    map[string]string{"app": "demo"},
			targetRefs:     targetSelectorPolicyRefs(routeGroup, "HTTPRoute", map[string]string{}),
			expectedPolicy: 1,
		},
		{
			name:           "empty_selector_matches_unlabeled_route",
			routeLabels:    nil,
			targetRefs:     targetSelectorPolicyRefs(routeGroup, "HTTPRoute", map[string]string{}),
			expectedPolicy: 1,
		},
		{
			name:           "matching_selector_matches_route",
			routeLabels:    map[string]string{"app": "demo"},
			targetRefs:     targetSelectorPolicyRefs(routeGroup, "HTTPRoute", map[string]string{"app": "demo"}),
			expectedPolicy: 1,
		},
		{
			name:           "nonmatching_selector_skips_unlabeled_route",
			routeLabels:    nil,
			targetRefs:     targetSelectorPolicyRefs(routeGroup, "HTTPRoute", map[string]string{"app": "demo"}),
			expectedPolicy: 0,
		},
		{
			name:           "nonmatching_selector_skips_other_labels",
			routeLabels:    map[string]string{"app": "other"},
			targetRefs:     targetSelectorPolicyRefs(routeGroup, "HTTPRoute", map[string]string{"app": "demo"}),
			expectedPolicy: 0,
		},
		{
			name:           "named_ref_attaches_once",
			routeLabels:    map[string]string{"app": "demo"},
			targetRefs:     namedTargetPolicyRefs(routeGroup, "HTTPRoute", "httproute"),
			expectedPolicy: 1,
		},
		{
			name:           "named_ref_does_not_select_other_route",
			routeLabels:    map[string]string{"app": "demo"},
			targetRefs:     namedTargetPolicyRefs(routeGroup, "HTTPRoute", "other-route"),
			expectedPolicy: 0,
		},
	}

	for _, tt := range routeCases {
		t.Run("route/"+tt.name, func(t *testing.T) {
			rtidx := preRouteIndex(t, []any{
				newRoute(tt.routeLabels),
				newTrafficPolicy(tt.targetRefs),
			})
			h := rtidx.FetchHttp(krt.TestingDummyContext{}, "default", "httproute")
			require.NotNil(t, h)
			require.Len(t, h.AttachedPolicies.Policies[wellknown.TrafficPolicyGVK.GroupKind()], tt.expectedPolicy)
		})
	}

	newService := func(labels map[string]string) *corev1.Service {
		return &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "backend-service",
				Namespace: "default",
				Labels:    labels,
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Name: "https", Port: 443}},
			},
		}
	}

	serviceCases := []struct {
		name           string
		serviceLabels  map[string]string
		targetRefs     []ir.PolicyRef
		expectedPolicy int
	}{
		{
			name:           "empty_selector_matches_labeled_service",
			serviceLabels:  map[string]string{"app": "demo"},
			targetRefs:     targetSelectorPolicyRefs("", "Service", map[string]string{}),
			expectedPolicy: 1,
		},
		{
			name:           "empty_selector_matches_unlabeled_service",
			serviceLabels:  nil,
			targetRefs:     targetSelectorPolicyRefs("", "Service", map[string]string{}),
			expectedPolicy: 1,
		},
		{
			name:           "matching_selector_matches_service",
			serviceLabels:  map[string]string{"app": "demo"},
			targetRefs:     targetSelectorPolicyRefs("", "Service", map[string]string{"app": "demo"}),
			expectedPolicy: 1,
		},
		{
			name:           "nonmatching_selector_skips_unlabeled_service",
			serviceLabels:  nil,
			targetRefs:     targetSelectorPolicyRefs("", "Service", map[string]string{"app": "demo"}),
			expectedPolicy: 0,
		},
		{
			name:           "named_ref_attaches_once",
			serviceLabels:  map[string]string{"app": "demo"},
			targetRefs:     namedTargetPolicyRefs("", "Service", "backend-service"),
			expectedPolicy: 1,
		},
		{
			name:           "named_ref_does_not_select_other_service",
			serviceLabels:  map[string]string{"app": "demo"},
			targetRefs:     namedTargetPolicyRefs("", "Service", "other-service"),
			expectedPolicy: 0,
		},
	}

	for _, tt := range serviceCases {
		t.Run("service/"+tt.name, func(t *testing.T) {
			attached := attachTargetSelectorPoliciesToService(t, newService(tt.serviceLabels), tt.targetRefs)
			require.Len(t, attached.Policies[wellknown.BackendConfigPolicyGVK.GroupKind()], tt.expectedPolicy)
		})
	}
}

func targetSelectorPolicyRefs(group, kind string, matchLabels map[string]string) []ir.PolicyRef {
	return pluginutils.TargetRefsToPolicyRefsWithSectionName(nil, []shared.LocalPolicyTargetSelectorWithSectionName{{
		LocalPolicyTargetSelector: shared.LocalPolicyTargetSelector{
			Group:       gwv1.Group(group),
			Kind:        gwv1.Kind(kind),
			MatchLabels: matchLabels,
		},
	}})
}

func namedTargetPolicyRefs(group, kind, name string) []ir.PolicyRef {
	return pluginutils.TargetRefsToPolicyRefsWithSectionName([]shared.LocalPolicyTargetReferenceWithSectionName{{
		LocalPolicyTargetReference: shared.LocalPolicyTargetReference{
			Group: gwv1.Group(group),
			Kind:  gwv1.Kind(kind),
			Name:  gwv1.ObjectName(name),
		},
	}}, nil)
}

func attachTargetSelectorPoliciesToService(t *testing.T, service *corev1.Service, targetRefs []ir.PolicyRef) ir.AttachedPolicies {
	t.Helper()
	now := time.Now()
	policy := ir.PolicyWrapper{
		ObjectSource: ir.ObjectSource{
			Group:     wellknown.BackendConfigPolicyGVK.Group,
			Kind:      wellknown.BackendConfigPolicyGVK.Kind,
			Namespace: "default",
			Name:      "policy",
		},
		Policy:     &kgateway.BackendConfigPolicy{},
		PolicyIR:   testPolicyIR{ct: now},
		TargetRefs: targetRefs,
	}

	mock := krttest.NewMock(t, []any{service, policy})
	services := krttest.GetMockCollection[*corev1.Service](mock)
	policyCol := krttest.GetMockCollection[ir.PolicyWrapper](mock)
	policies := NewPolicyIndex(
		krtutil.KrtOptions{},
		sdk.ContributesPolicies{
			wellknown.BackendConfigPolicyGVK.GroupKind(): {
				Policies:       policyCol,
				ProcessBackend: func(context.Context, ir.PolicyIR, ir.BackendObjectIR, *envoyclusterv3.Cluster) {},
			},
		},
		apisettings.Settings{},
	)
	refgrants := NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
	backends := NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	serviceBackends := krt.NewManyCollection(services, func(kctx krt.HandlerContext, svc *corev1.Service) []ir.BackendObjectIR {
		out := make([]ir.BackendObjectIR, 0, len(svc.Spec.Ports))
		for _, port := range svc.Spec.Ports {
			backend := ir.NewBackendObjectIR(ir.ObjectSource{
				Group:     svcGk.Group,
				Kind:      svcGk.Kind,
				Namespace: svc.Namespace,
				Name:      svc.Name,
			}, port.Port, "", "")
			backend.Obj = svc
			backend.PortName = port.Name
			out = append(out, backend)
		}
		return out
	})
	backends.AddBackends(svcGk, serviceBackends)

	services.WaitUntilSynced(nil)
	policyCol.WaitUntilSynced(nil)
	for !backends.HasSynced() || !policies.HasSynced() || !refgrants.HasSynced() {
		time.Sleep(time.Second / 10)
	}

	src := ir.ObjectSource{
		Group:     wellknown.HTTPRouteGVK.Group,
		Kind:      wellknown.HTTPRouteGVK.Kind,
		Namespace: "default",
		Name:      "route",
	}
	backend, err := backends.GetBackendFromRef(krt.TestingDummyContext{}, src, gwv1.BackendObjectReference{
		Name: gwv1.ObjectName(service.Name),
		Port: new(gwv1.PortNumber(443)),
	})
	require.NoError(t, err)
	return backend.AttachedPolicies
}
