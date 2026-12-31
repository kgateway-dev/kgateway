package krtcollections_test

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

func TestTransformGRPCRoute(t *testing.T) {
	svcGk := schema.GroupKind{
		Group: "",
		Kind:  "Service",
	}

	// Create test cases with different GRPCRoute configurations
	testCases := []struct {
		name           string
		grpcRoute      *gwv1.GRPCRoute
		services       []*corev1.Service
		referenceGrant *gwv1b1.ReferenceGrant
		expectedResult func(httpRouteIR *ir.HttpRouteIR) bool
	}{
		{
			name: "basic_grpc_route",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Hostnames: []gwv1.Hostname{"test.example.com"},
					Rules: []gwv1.GRPCRouteRule{
						{
							Matches: []gwv1.GRPCRouteMatch{
								{
									Method: &gwv1.GRPCMethodMatch{
										Service: new("TestService"),
										Method:  new("TestMethod"),
										Type:    new(gwv1.GRPCMethodMatchExact),
									},
								},
							},
							BackendRefs: []gwv1.GRPCBackendRef{
								{
									BackendRef: gwv1.BackendRef{
										BackendObjectReference: gwv1.BackendObjectReference{
											Name: "test-service",
											Port: new(gwv1.PortNumber(8080)),
										},
									},
								},
							},
						},
					},
				},
			},
			services: []*corev1.Service{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-service",
						Namespace: "default",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{
							{
								Name: "grpc",
								Port: 8080,
							},
						},
					},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				if httpRouteIR == nil {
					return false
				}

				// Verify the basic properties were copied
				if httpRouteIR.Name != "test-grpc-route" ||
					httpRouteIR.Namespace != "default" ||
					len(httpRouteIR.Hostnames) != 1 ||
					httpRouteIR.Hostnames[0] != "test.example.com" {
					return false
				}

				// Verify rules were transformed correctly
				if len(httpRouteIR.Rules) != 1 {
					return false
				}

				// Verify matches
				rule := httpRouteIR.Rules[0]
				if len(rule.Matches) != 1 {
					return false
				}

				match := rule.Matches[0]
				if match.Path == nil ||
					*match.Path.Value != "/TestService/TestMethod" ||
					*match.Path.Type != gwv1.PathMatchExact {
					return false
				}

				// Verify backends
				if len(rule.Backends) != 1 {
					return false
				}

				backend := rule.Backends[0]
				if backend.Backend == nil ||
					backend.Backend.ClusterName != "service_default_test-service_8080" {
					return false
				}

				return true
			},
		},
		{
			name: "grpc_route_with_regex_method",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route-regex",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{
						{
							Matches: []gwv1.GRPCRouteMatch{
								{
									Method: &gwv1.GRPCMethodMatch{
										Service: new("TestService"),
										Type:    new(gwv1.GRPCMethodMatchRegularExpression),
									},
								},
							},
							BackendRefs: []gwv1.GRPCBackendRef{
								{
									BackendRef: gwv1.BackendRef{
										BackendObjectReference: gwv1.BackendObjectReference{
											Name: "test-service",
											Port: new(gwv1.PortNumber(8080)),
										},
									},
								},
							},
						},
					},
				},
			},
			services: []*corev1.Service{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-service",
						Namespace: "default",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{
							{
								Name: "grpc",
								Port: 8080,
							},
						},
					},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				if httpRouteIR == nil {
					return false
				}

				// Verify the rules were transformed correctly
				if len(httpRouteIR.Rules) != 1 {
					return false
				}

				// Verify matches - should use regex path type
				rule := httpRouteIR.Rules[0]
				if len(rule.Matches) != 1 {
					return false
				}

				match := rule.Matches[0]
				if match.Path == nil ||
					*match.Path.Type != gwv1.PathMatchRegularExpression ||
					*match.Path.Value != "/(?:TestService)/.+" {
					return false
				}

				return true
			},
		},
		{
			name: "grpc_route_with_regex_alternation",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route-alternation",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{{
						Matches: []gwv1.GRPCRouteMatch{
							{Method: &gwv1.GRPCMethodMatch{
								Type:    new(gwv1.GRPCMethodMatchRegularExpression),
								Service: new("foo|bar"),
								Method:  new("Get"),
							}},
							{Method: &gwv1.GRPCMethodMatch{
								Type:    new(gwv1.GRPCMethodMatchRegularExpression),
								Service: new("Service"),
								Method:  new("Get|List"),
							}},
							{Method: &gwv1.GRPCMethodMatch{
								Type:    new(gwv1.GRPCMethodMatchRegularExpression),
								Service: new("foo|bar"),
							}},
							{Method: &gwv1.GRPCMethodMatch{
								Type:   new(gwv1.GRPCMethodMatchRegularExpression),
								Method: new("Get|List"),
							}},
							{Method: &gwv1.GRPCMethodMatch{
								Type:    new(gwv1.GRPCMethodMatchRegularExpression),
								Service: new("foo|bar"),
								Method:  new("Get|List"),
							}},
						},
					}},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				testCases := []struct {
					matchingPaths    []string
					nonMatchingPaths []string
				}{
					{
						matchingPaths:    []string{"/foo/Get", "/bar/Get"},
						nonMatchingPaths: []string{"/foo", "bar/Get", "/foo/List"},
					},
					{
						matchingPaths:    []string{"/Service/Get", "/Service/List"},
						nonMatchingPaths: []string{"List", "/Other/Get", "/Service/ListExtra"},
					},
					{
						matchingPaths:    []string{"/foo/Get", "/bar/List"},
						nonMatchingPaths: []string{"/foo", "bar/Get", "/other/Get"},
					},
					{
						matchingPaths:    []string{"/foo/Get", "/bar/List"},
						nonMatchingPaths: []string{"/foo/GetExtra", "List", "/foo/Other"},
					},
					{
						matchingPaths:    []string{"/foo/Get", "/foo/List", "/bar/Get", "/bar/List"},
						nonMatchingPaths: []string{"/foo", "List", "/other/List"},
					},
				}
				if httpRouteIR == nil || len(httpRouteIR.Rules) != 1 || len(httpRouteIR.Rules[0].Matches) != len(testCases) {
					return false
				}
				for i, tc := range testCases {
					match := httpRouteIR.Rules[0].Matches[i]
					if match.Path == nil || match.Path.Value == nil || match.Path.Type == nil || *match.Path.Type != gwv1.PathMatchRegularExpression {
						return false
					}
					// Envoy matches the entire path, rather than a substring.
					pattern, err := regexp.Compile("^(?:" + *match.Path.Value + ")$")
					if err != nil {
						return false
					}
					for _, path := range tc.matchingPaths {
						if !pattern.MatchString(path) {
							return false
						}
					}
					if slices.ContainsFunc(tc.nonMatchingPaths, pattern.MatchString) {
						return false
					}
				}
				return true
			},
		},
		{
			name: "grpc_route_with_headers",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route-headers",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{
						{
							Matches: []gwv1.GRPCRouteMatch{
								{
									Method: &gwv1.GRPCMethodMatch{
										Service: new("TestService"),
										Method:  new("TestMethod"),
									},
									Headers: []gwv1.GRPCHeaderMatch{
										{
											Name:  "x-test-header",
											Value: "test-value",
											Type:  new(gwv1.GRPCHeaderMatchExact),
										},
									},
								},
							},
							BackendRefs: []gwv1.GRPCBackendRef{
								{
									BackendRef: gwv1.BackendRef{
										BackendObjectReference: gwv1.BackendObjectReference{
											Name: "test-service",
											Port: new(gwv1.PortNumber(8080)),
										},
									},
								},
							},
						},
					},
				},
			},
			services: []*corev1.Service{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-service",
						Namespace: "default",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{
							{
								Name: "grpc",
								Port: 8080,
							},
						},
					},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				if httpRouteIR == nil {
					return false
				}

				// Verify headers were transformed correctly
				if len(httpRouteIR.Rules) != 1 {
					return false
				}

				rule := httpRouteIR.Rules[0]
				if len(rule.Matches) != 1 {
					return false
				}

				match := rule.Matches[0]
				if len(match.Headers) != 1 {
					return false
				}

				header := match.Headers[0]
				if string(header.Name) != "x-test-header" ||
					header.Value != "test-value" ||
					*header.Type != gwv1.HeaderMatchExact {
					return false
				}

				return true
			},
		},
		{
			name: "cross_namespace_backend",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route-cross-ns",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{
						{
							Matches: []gwv1.GRPCRouteMatch{
								{
									Method: &gwv1.GRPCMethodMatch{
										Service: new("TestService"),
									},
								},
							},
							BackendRefs: []gwv1.GRPCBackendRef{
								{
									BackendRef: gwv1.BackendRef{
										BackendObjectReference: gwv1.BackendObjectReference{
											Name:      "test-service",
											Namespace: new(gwv1.Namespace("other")),
											Port:      new(gwv1.PortNumber(8080)),
										},
									},
								},
							},
						},
					},
				},
			},
			services: []*corev1.Service{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-service",
						Namespace: "other",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{
							{
								Name: "grpc",
								Port: 8080,
							},
						},
					},
				},
			},
			referenceGrant: &gwv1b1.ReferenceGrant{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "allow-grpc-to-service",
					Namespace: "other",
				},
				Spec: gwv1b1.ReferenceGrantSpec{
					From: []gwv1b1.ReferenceGrantFrom{
						{
							Group:     gwv1.Group("gateway.networking.k8s.io"),
							Kind:      gwv1.Kind("GRPCRoute"),
							Namespace: gwv1.Namespace("default"),
						},
					},
					To: []gwv1b1.ReferenceGrantTo{
						{
							Group: gwv1.Group(""),
							Kind:  gwv1.Kind("Service"),
						},
					},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				if httpRouteIR == nil {
					return false
				}

				// Verify cross-namespace backend is configured correctly
				if len(httpRouteIR.Rules) != 1 {
					return false
				}

				rule := httpRouteIR.Rules[0]
				if len(rule.Backends) != 1 {
					return false
				}

				backend := rule.Backends[0]
				if backend.Backend == nil ||
					backend.Backend.ClusterName != "service_other_test-service_8080" ||
					backend.Backend.Err != nil {
					return false
				}

				return true
			},
		},
		{
			name: "no_method_match",
			grpcRoute: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route-no-method",
					Namespace: "default",
				},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{
						{
							Matches: []gwv1.GRPCRouteMatch{
								{
									// No method match
								},
							},
							BackendRefs: []gwv1.GRPCBackendRef{
								{
									BackendRef: gwv1.BackendRef{
										BackendObjectReference: gwv1.BackendObjectReference{
											Name: "test-service",
											Port: new(gwv1.PortNumber(8080)),
										},
									},
								},
							},
						},
					},
				},
			},
			services: []*corev1.Service{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-service",
						Namespace: "default",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{
							{
								Name: "grpc",
								Port: 8080,
							},
						},
					},
				},
			},
			expectedResult: func(httpRouteIR *ir.HttpRouteIR) bool {
				if httpRouteIR == nil {
					return false
				}

				// Verify default path is set for no method match
				if len(httpRouteIR.Rules) != 1 {
					return false
				}

				rule := httpRouteIR.Rules[0]
				if len(rule.Matches) != 1 {
					return false
				}

				match := rule.Matches[0]
				if match.Path == nil ||
					*match.Path.Value != "/" ||
					*match.Path.Type != gwv1.PathMatchPathPrefix {
					return false
				}

				return true
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock collections
			var allInputs []any
			allInputs = append(allInputs, tc.grpcRoute)
			for _, svc := range tc.services {
				allInputs = append(allInputs, svc)
			}
			if tc.referenceGrant != nil {
				allInputs = append(allInputs, tc.referenceGrant)
			}

			mock := krttest.NewMock(t, allInputs)

			// Setup collections
			grpcRoutes := krttest.GetMockCollection[*gwv1.GRPCRoute](mock)
			services := krttest.GetMockCollection[*corev1.Service](mock)
			refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
			policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})

			// Set up backend index
			backends := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
			backends.AddBackends(svcGk, k8sSvcUpstreams(services))

			// Create RouteIndex with minimal collections needed for GRPC route transformation
			routesIndex := krtcollections.NewRoutesIndex(
				krtutil.KrtOptions{},
				krttest.GetMockCollection[*gwv1.HTTPRoute](mock),
				grpcRoutes,
				krttest.GetMockCollection[*gwv1a2.TCPRoute](mock),
				krttest.GetMockCollection[*gwv1a2.TLSRoute](mock),
				policies,
				backends,
				refgrants,
				apisettings.Settings{},
			)
			// Wait until collections are synced
			// grpcRoutes.WaitUntilSynced(context.Background().Done())
			services.WaitUntilSynced(context.Background().Done())
			if tc.referenceGrant != nil {
				refgrants.HasSynced()
			}

			for !routesIndex.HasSynced() {
				time.Sleep(time.Second / 10)
			}

			// Get the GRPCRoute
			routeWrapper := routesIndex.Fetch(krt.TestingDummyContext{},
				schema.GroupKind{Group: "gateway.networking.k8s.io", Kind: "GRPCRoute"},
				tc.grpcRoute.Namespace,
				tc.grpcRoute.Name)

			// Ensure we got a result
			assert.NotNil(t, routeWrapper, "Expected to get a RouteWrapper")

			// Verify the transformed route
			httpRouteIR, ok := routeWrapper.Route.(*ir.HttpRouteIR)
			assert.True(t, ok, "Expected route to be HttpRouteIR")

			// Run the test-specific validation
			assert.True(t, tc.expectedResult(httpRouteIR), "Route did not match expected transformation")
		})
	}
}

// Helper function to create service backend collections
func k8sSvcUpstreams(services krt.Collection[*corev1.Service]) krt.Collection[ir.BackendObjectIR] {
	return krt.NewManyCollection(services, func(kctx krt.HandlerContext, svc *corev1.Service) []ir.BackendObjectIR {
		uss := []ir.BackendObjectIR{}

		for _, port := range svc.Spec.Ports {
			backend := ir.NewBackendObjectIR(ir.ObjectSource{
				Kind:      "Service",
				Group:     "",
				Namespace: svc.Namespace,
				Name:      svc.Name,
			}, port.Port, "", "")
			backend.Obj = svc

			uss = append(uss, backend)
		}
		return uss
	})
}

// A GRPCRoute RequestMirror to another namespace must be checked against
// ReferenceGrants naming GRPCRoute, not HTTPRoute.
func TestGRPCRouteMirrorReferenceGrant(t *testing.T) {
	svcGk := schema.GroupKind{Group: "", Kind: "Service"}

	testCases := []struct {
		name          string
		grantFromKind gwv1.Kind
		expectMirror  bool
	}{
		{name: "grant_from_grpcroute_allows_mirror", grantFromKind: "GRPCRoute", expectMirror: true},
		{name: "grant_from_httproute_denies_mirror", grantFromKind: "HTTPRoute", expectMirror: false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			route := &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{Name: "mirror-route", Namespace: "default"},
				Spec: gwv1.GRPCRouteSpec{
					Rules: []gwv1.GRPCRouteRule{{
						Filters: []gwv1.GRPCRouteFilter{{
							Type: gwv1.GRPCRouteFilterRequestMirror,
							RequestMirror: &gwv1.HTTPRequestMirrorFilter{
								BackendRef: gwv1.BackendObjectReference{
									Name:      "mirror-svc",
									Namespace: new(gwv1.Namespace("other")),
									Port:      new(gwv1.PortNumber(8080)),
								},
							},
						}},
					}},
				},
			}
			svc := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "mirror-svc", Namespace: "other"},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "grpc", Port: 8080}}},
			}
			grant := &gwv1b1.ReferenceGrant{
				ObjectMeta: metav1.ObjectMeta{Name: "allow-mirror", Namespace: "other"},
				Spec: gwv1b1.ReferenceGrantSpec{
					From: []gwv1b1.ReferenceGrantFrom{{
						Group:     gwv1.GroupName,
						Kind:      tc.grantFromKind,
						Namespace: "default",
					}},
					To: []gwv1b1.ReferenceGrantTo{{Group: "", Kind: "Service"}},
				},
			}

			mock := krttest.NewMock(t, []any{route, svc, grant})
			services := krttest.GetMockCollection[*corev1.Service](mock)
			refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)
			policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})
			backends := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
			backends.AddBackends(svcGk, k8sSvcUpstreams(services))
			routesIndex := krtcollections.NewRoutesIndex(
				krtutil.KrtOptions{},
				krttest.GetMockCollection[*gwv1.HTTPRoute](mock),
				krttest.GetMockCollection[*gwv1.GRPCRoute](mock),
				krttest.GetMockCollection[*gwv1a2.TCPRoute](mock),
				krttest.GetMockCollection[*gwv1a2.TLSRoute](mock),
				policies,
				backends,
				refgrants,
				apisettings.Settings{},
			)
			services.WaitUntilSynced(context.Background().Done())
			for !routesIndex.HasSynced() {
				time.Sleep(time.Second / 10)
			}

			rw := routesIndex.Fetch(krt.TestingDummyContext{},
				schema.GroupKind{Group: gwv1.GroupName, Kind: "GRPCRoute"}, route.Namespace, route.Name)
			require.NotNil(t, rw, "expected the GRPCRoute to be indexed")
			httpRouteIR, ok := rw.Route.(*ir.HttpRouteIR)
			require.True(t, ok, "expected route to be HttpRouteIR")
			require.Len(t, httpRouteIR.Rules, 1)

			atts := httpRouteIR.Rules[0].ExtensionRefs.Policies[ir.VirtualBuiltInGK]
			require.Len(t, atts, 1, "expected the mirror filter to be attached")
			cluster := krtcollections.MirrorClusterForTest(atts[0].PolicyIr)
			if tc.expectMirror {
				assert.Equal(t, "service_other_mirror-svc_8080", cluster)
			} else {
				assert.Empty(t, cluster, "mirror should be denied without a GRPCRoute ReferenceGrant")
			}
		})
	}
}
