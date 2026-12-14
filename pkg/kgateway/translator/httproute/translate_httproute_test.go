package httproute_test

import (
	"context"
	"errors"
	"testing"

	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/httproute"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// gatewayHTTPRouteTranslatorFixture holds the state shared by all
// GatewayHttpRouteTranslator tests. Each subtest builds a fresh one.
type gatewayHTTPRouteTranslatorFixture struct {
	ctrl *gomock.Controller
	ctx  context.Context

	// Shared variables for all tests
	route             *gwv1.HTTPRoute
	routeir           *ir.HttpRouteIR
	routeInfo         *query.RouteInfo
	parentRef         *gwv1.ParentReference
	baseReporter      reporter.Reporter
	parentRefReporter reporter.ParentRefReporter
	reportsMap        reports.ReportMap
}

func newGatewayHTTPRouteTranslatorFixture(t *testing.T) *gatewayHTTPRouteTranslatorFixture {
	t.Helper()
	f := &gatewayHTTPRouteTranslatorFixture{}
	f.ctrl = gomock.NewController(t)
	t.Cleanup(f.ctrl.Finish)
	f.ctx = context.Background()

	// Common setup for both happy path and negative test cases
	f.parentRef = &gwv1.ParentReference{
		Name: "my-gw",
	}
	f.route = &gwv1.HTTPRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.HTTPRouteKind,
			APIVersion: gwv1.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo-httproute",
			Namespace: "bar",
		},
		Spec: gwv1.HTTPRouteSpec{
			Hostnames: []gwv1.Hostname{"example.com"},
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					*f.parentRef,
				},
			},
			// Rules are populated in specific test cases
		},
	}
	f.routeir = &ir.HttpRouteIR{
		ObjectSource: ir.ObjectSource{
			Namespace: f.route.Namespace,
			Name:      f.route.Name,
			Kind:      f.route.Kind,
			Group:     gwv1.GroupVersion.Group,
		},
		SourceObject: f.route,
		ParentRefs:   []gwv1.ParentReference{*f.parentRef},
		Hostnames:    []string{"example.com"},
	}

	f.reportsMap = reports.NewReportMap()
	f.baseReporter = reports.NewReporter(&f.reportsMap)
	f.parentRefReporter = f.baseReporter.Route(f.route).ParentRef(f.parentRef)
	return f
}

func TestGatewayHttpRouteTranslator(t *testing.T) {
	t.Run("HTTPRoute resource routing with Service backendRef", func(t *testing.T) {
		t.Run("when referencing a valid backing service", func(t *testing.T) {
			t.Run("translates the route correctly", func(t *testing.T) {
				g := NewWithT(t)
				f := newGatewayHTTPRouteTranslatorFixture(t)

				// Setup the backing service
				backingSvc := &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "foo",
						Namespace: "bar",
					},
					Spec: corev1.ServiceSpec{
						Ports: []corev1.ServicePort{{
							Name: "http",
							Port: 8080,
						}},
					},
				}
				// Setup the backendObjIR
				backend := ir.NewBackendObjectIR(ir.ObjectSource{
					Namespace: backingSvc.Namespace,
					Name:      backingSvc.Name,
					Kind:      "Service",
					Group:     "",
				}, 8080, "", "")
				backend.Obj = backingSvc
				up := &backend
				// Setup the route rules
				f.route.Spec.Rules = []gwv1.HTTPRouteRule{
					{
						Matches: []gwv1.HTTPRouteMatch{
							{Path: &gwv1.HTTPPathMatch{
								Type:  new(gwv1.PathMatchPathPrefix),
								Value: new("/"),
							}},
						},
						BackendRefs: []gwv1.HTTPBackendRef{
							{
								BackendRef: gwv1.BackendRef{
									BackendObjectReference: gwv1.BackendObjectReference{
										Name:      gwv1.ObjectName("foo"),
										Namespace: new(gwv1.Namespace("bar")),
										Kind:      new(gwv1.Kind("Service")),
										Port:      new(gwv1.PortNumber(8080)),
									},
								},
							},
						},
					},
				}
				f.routeir.Rules = []ir.HttpRouteRuleIR{
					{
						Matches: f.route.Spec.Rules[0].Matches,
						Backends: []ir.HttpBackendOrDelegate{
							{
								Backend: &ir.BackendRefIR{},
							},
						},
					},
				}
				f.routeir.Rules[0].Backends[0].Backend.BackendObject = up
				f.routeir.Rules[0].Backends[0].Backend.ClusterName = up.ClusterName()

				// Add backing service to backend map

				// Build RouteInfo
				f.routeInfo = &query.RouteInfo{
					Object: f.routeir,
				}

				routes := httproute.TranslateGatewayHTTPRouteRules(f.ctx, f.routeInfo, f.parentRefReporter, f.baseReporter)

				g.Expect(routes).To(HaveLen(1))
				g.Expect(routes[0].Name).To(Equal("httproute-foo-httproute-bar-0-0"))
				g.Expect(routes[0].Backends[0].Backend.ClusterName).To(Equal(up.ClusterName()))
				g.Expect(routes[0].Match.Path.Type).To(BeEquivalentTo(new(gwv1.PathMatchPathPrefix)))
				g.Expect(routes[0].Match.Path.Value).To(BeEquivalentTo(new("/")))

				routeStatus := f.reportsMap.BuildRouteStatus(f.ctx, f.route, wellknown.DefaultGatewayClassName)
				g.Expect(routeStatus).NotTo(BeNil())
				g.Expect(routeStatus.Parents).To(HaveLen(1))
				t.Log("verifying the route was accepted")
				accepted := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionAccepted))
				g.Expect(accepted).NotTo(BeNil())
				g.Expect(accepted.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(accepted.Reason).To(BeEquivalentTo(gwv1.RouteReasonAccepted))
				t.Log("verifying the route was resolved correctly")
				resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				g.Expect(resolvedRefs).NotTo(BeNil())
				g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(resolvedRefs.Reason).To(BeEquivalentTo(gwv1.RouteReasonResolvedRefs))
			})
		})

		t.Run("when referencing a non-existent backing service", func(t *testing.T) {
			t.Run("falls back to a blackhole cluster", func(t *testing.T) {
				g := NewWithT(t)
				f := newGatewayHTTPRouteTranslatorFixture(t)

				// The referenced Service does not exist, so there is no backend object to
				// build: the route IR below carries only the resolution error.
				f.route.Spec.Rules = []gwv1.HTTPRouteRule{
					{
						Matches: []gwv1.HTTPRouteMatch{
							{Path: &gwv1.HTTPPathMatch{
								Type:  new(gwv1.PathMatchPathPrefix),
								Value: new("/"),
							}},
						},
						BackendRefs: []gwv1.HTTPBackendRef{
							{
								BackendRef: gwv1.BackendRef{
									BackendObjectReference: gwv1.BackendObjectReference{
										Name:      gwv1.ObjectName("foo"),
										Namespace: new(gwv1.Namespace("bar")),
										Kind:      new(gwv1.Kind("Service")),
										Port:      new(gwv1.PortNumber(8080)),
									},
								},
							},
						},
					},
				}
				f.routeir.Rules = []ir.HttpRouteRuleIR{
					{
						Matches: f.route.Spec.Rules[0].Matches,
						Backends: []ir.HttpBackendOrDelegate{
							{
								Backend: &ir.BackendRefIR{},
							},
						},
					},
				}
				// simulate a missing service
				f.routeir.Rules[0].Backends[0].Backend.Err = errors.New("missing upstream")
				f.routeir.Rules[0].Backends[0].Backend.ClusterName = "blackhole_cluster"
				// Build RouteInfo
				f.routeInfo = &query.RouteInfo{
					Object: f.routeir,
				}

				routes := httproute.TranslateGatewayHTTPRouteRules(f.ctx, f.routeInfo, f.parentRefReporter, f.baseReporter)

				g.Expect(routes).To(HaveLen(1))
				g.Expect(routes[0].Name).To(Equal("httproute-foo-httproute-bar-0-0"))
				g.Expect(routes[0].Backends[0].Backend.ClusterName).To(Equal("blackhole_cluster"))
				g.Expect(routes[0].Match.Path.Type).To(BeEquivalentTo(new(gwv1.PathMatchPathPrefix)))
				g.Expect(routes[0].Match.Path.Value).To(BeEquivalentTo(new("/")))

				routeStatus := f.reportsMap.BuildRouteStatus(f.ctx, f.route, wellknown.DefaultGatewayClassName)
				g.Expect(routeStatus).NotTo(BeNil())
				g.Expect(routeStatus.Parents).To(HaveLen(1))
				t.Log("verifying the route was accepted")
				accepted := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionAccepted))
				g.Expect(accepted).NotTo(BeNil())
				g.Expect(accepted.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(accepted.Reason).To(BeEquivalentTo(gwv1.RouteConditionAccepted))
				t.Log("verifying the route was not able to resolve the backend")
				resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				g.Expect(resolvedRefs).NotTo(BeNil())
				g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(resolvedRefs.Reason).To(BeEquivalentTo(gwv1.RouteReasonBackendNotFound))
			})
		})
	})

	// multiple route actions
	// TODO: Multiple route actoins are implemented in plugins now, so these should go to their unit tests
	// or alternatively, to the ir  translator unit tests.

	//		var (
	//			route             *gwv1.HTTPRoute
	//			routeInfo         *query.RouteInfo
	//			baseReporter      reporter.Reporter
	//			parentRefReporter reports.ParentRefReporter
	//			reportsMap        reports.ReportMap
	//		)
	//
	//		// Helper function to create a DirectResponse
	//		createDirectResponse := func(name, namespace string, status uint32) *v1alpha1.DirectResponse {
	//			return &v1alpha1.DirectResponse{
	//				ObjectMeta: metav1.ObjectMeta{
	//					Name:      name,
	//					Namespace: namespace,
	//				},
	//				Spec: v1alpha1.DirectResponseSpec{
	//					StatusCode: status,
	//				},
	//			}
	//		}
	//
	//		// Helper function to create a basic HTTPRoute with a ParentRef
	//		createHTTPRoute := func(backendRefs []gwv1.HTTPBackendRef, filters []gwv1.HTTPRouteFilter) *gwv1.HTTPRoute {
	//			parentRef := &gwv1.ParentReference{Name: "my-gw"}
	//
	//			return &gwv1.HTTPRoute{
	//				ObjectMeta: metav1.ObjectMeta{
	//					Name:      "foo-httproute",
	//					Namespace: "bar",
	//				},
	//				Spec: gwv1.HTTPRouteSpec{
	//					Hostnames: []gwv1.Hostname{"example.com"},
	//					CommonRouteSpec: gwv1.CommonRouteSpec{
	//						ParentRefs: []gwv1.ParentReference{*parentRef},
	//					},
	//					Rules: []gwv1.HTTPRouteRule{{
	//						Matches: []gwv1.HTTPRouteMatch{{
	//							Path: &gwv1.HTTPPathMatch{
	//								Type:  new(gwv1.PathMatchPathPrefix),
	//								Value: new("/"),
	//							},
	//						}},
	//						BackendRefs: backendRefs,
	//						Filters:     filters,
	//					}},
	//				},
	//			}
	//		}
	//
	//		// Common BeforeEach block for initializing reports and parentRef
	//		BeforeEach(func() {
	//			reportsMap = reports.NewReportMap()
	//			baseReporter = reports.NewReporter(&reportsMap)
	//		})

	/* TODO: this needs to move to the direct response plugin unit tests
	When("an HTTPRoute configures the backendRef and direct response actions", func() {
		var (
			backingSvc *corev1.Service
		)
		BeforeEach(func() {
			backingSvc = &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "bar",
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{
						Name: "http",
						Port: 8080,
					}},
				},
			}

			dr := createDirectResponse("test", "bar", 200)
			deps = append(deps, dr)

			backendRefs := []gwv1.HTTPBackendRef{{
				BackendRef: gwv1.BackendRef{
					BackendObjectReference: gwv1.BackendObjectReference{
						Name:      gwv1.ObjectName(backingSvc.GetName()),
						Namespace: new(gwv1.Namespace(backingSvc.GetNamespace())),
						Kind:      new(gwv1.Kind("Service")),
						Port:      new(gwv1.PortNumber(backingSvc.Spec.Ports[0].Port)),
					},
				},
			}}

			filters := []gwv1.HTTPRouteFilter{{
				Type: gwv1.HTTPRouteFilterExtensionRef,
				ExtensionRef: &gwv1.LocalObjectReference{
					Group: v1alpha1.GroupName,
					Kind:  v1alpha1.DirectResponseKind,
					Name:  gwv1.ObjectName(dr.GetName()),
				},
			}}

			route = createHTTPRoute(backendRefs, filters)
			backends := query.NewBackendMap[client.Object]()
			backends.Add(route.Spec.Rules[0].BackendRefs[0].BackendObjectReference, backingSvc)
			routeInfo = &query.RouteInfo{
				Object:   route,
				Backends: backends,
			}
			parentRefReporter = baseReporter.Route(route).ParentRef(&gwv1.ParentReference{Name: "my-gw"})
		})

		It("should replace the route due to incompatible filters being configured", func() {
			routes := httproute.TranslateGatewayHTTPRouteRules(ctx, pluginRegistry, gwListener, routeInfo, parentRefReporter, baseReporter)
			Expect(routes).To(HaveLen(1))
			Expect(routes[0].GetAction()).To(BeEquivalentTo(directresponse.ErrorResponseAction()))

			routeStatus := reportsMap.BuildRouteStatus(ctx, route, "")
			Expect(routeStatus).NotTo(BeNil())
			Expect(routeStatus.Parents).To(HaveLen(1))
			By("verifying the route was not accepted")
			accepted := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionAccepted))
			Expect(accepted).NotTo(BeNil())
			Expect(accepted.Status).To(Equal(metav1.ConditionFalse))
			Expect(accepted.Reason).To(BeEquivalentTo(gwv1.RouteReasonIncompatibleFilters))
			By("verifying the route was resolved correctly")
			resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
			Expect(resolvedRefs).NotTo(BeNil())
			Expect(resolvedRefs.Status).To(Equal(metav1.ConditionTrue))
			Expect(resolvedRefs.Reason).To(BeEquivalentTo(gwv1.RouteReasonResolvedRefs))
		})
	})
	When("an HTTPRoute configures the redirect and direct response actions", func() {
		BeforeEach(func() {
			dr := createDirectResponse("test", "bar", 200)
			deps = append(deps, dr)

			filters := []gwv1.HTTPRouteFilter{
				{
					Type: gwv1.HTTPRouteFilterRequestRedirect,
					RequestRedirect: &gwv1.HTTPRequestRedirectFilter{
						Hostname:   new(gwv1.PreciseHostname("foo")),
						StatusCode: new(301),
					},
				},
				{
					Type: gwv1.HTTPRouteFilterExtensionRef,
					ExtensionRef: &gwv1.LocalObjectReference{
						Group: v1alpha1.GroupName,
						Kind:  v1alpha1.DirectResponseKind,
						Name:  gwv1.ObjectName(dr.GetName()),
					},
				},
			}

			route = createHTTPRoute(nil, filters)
			routeInfo = &query.RouteInfo{Object: route}
			parentRefReporter = baseReporter.Route(route).ParentRef(&gwv1.ParentReference{Name: "my-gw"})
		})

		It("should replace the route due to incompatible filters being configured", func() {
			routes := httproute.TranslateGatewayHTTPRouteRules(ctx, pluginRegistry, gwListener, routeInfo, parentRefReporter, baseReporter)
			Expect(routes).To(HaveLen(1))
			Expect(routes[0].GetAction()).To(BeEquivalentTo(directresponse.ErrorResponseAction()))

			routeStatus := reportsMap.BuildRouteStatus(ctx, route, "")
			Expect(routeStatus).NotTo(BeNil())
			Expect(routeStatus.Parents).To(HaveLen(1))
			By("verifying the route was not accepted due to incompatible filters")
			accepted := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionAccepted))
			Expect(accepted).NotTo(BeNil())
			Expect(accepted.Status).To(Equal(metav1.ConditionFalse))
			Expect(accepted.Reason).To(BeEquivalentTo(gwv1.RouteReasonIncompatibleFilters))
			By("verifying the route was resolved correctly")
			resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
			Expect(resolvedRefs).NotTo(BeNil())
			Expect(resolvedRefs.Status).To(Equal(metav1.ConditionTrue))
			Expect(resolvedRefs.Reason).To(BeEquivalentTo(gwv1.RouteReasonResolvedRefs))
		})
	})
	*/

	/* TODO: this needs to move to the builtin plugin unit tests
	When("an HTTPRoute configures the redirect and backendRef actions", func() {
		var (
			backingSvc *corev1.Service
		)
		BeforeEach(func() {
			backingSvc = &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "bar",
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{{
						Name: "http",
						Port: 8080,
					}},
				},
			}

			backendRefs := []gwv1.HTTPBackendRef{{
				BackendRef: gwv1.BackendRef{
					BackendObjectReference: gwv1.BackendObjectReference{
						Name:      gwv1.ObjectName(backingSvc.GetName()),
						Namespace: new(gwv1.Namespace(backingSvc.GetNamespace())),
						Kind:      new(gwv1.Kind("Service")),
						Port:      new(gwv1.PortNumber(backingSvc.Spec.Ports[0].Port)),
					},
				},
			}}

			filters := []gwv1.HTTPRouteFilter{
				{
					Type: gwv1.HTTPRouteFilterRequestRedirect,
					RequestRedirect: &gwv1.HTTPRequestRedirectFilter{
						Hostname:   new(gwv1.PreciseHostname("foo")),
						StatusCode: new(301),
					},
				},
			}

			route = createHTTPRoute(backendRefs, filters)
			backends := query.NewBackendMap[client.Object]()
			backends.Add(route.Spec.Rules[0].BackendRefs[0].BackendObjectReference, backingSvc)
			routeInfo = &query.RouteInfo{
				Object:   route,
				Backends: backends,
			}
			parentRefReporter = baseReporter.Route(route).ParentRef(&gwv1.ParentReference{Name: "my-gw"})
		})

		// Note(tim): the current behavior is that the redirect plugin will return an error
		// but the route won't be replaced with a 500 response. Similarly, the HTTPRoute will
		// reflect an ACCEPTED status as the HTTP route translator logs the error but doesn't
		// handle it.
		It("should ignore the redirect filter and translate the backendRef successfully", func() {
			routes := httproute.TranslateGatewayHTTPRouteRules(ctx, pluginRegistry, gwListener, routeInfo, parentRefReporter, baseReporter)
			Expect(routes).To(HaveLen(1))
			Expect(routes[0].GetAction()).To(BeEquivalentTo(&v1.Route_RouteAction{
				RouteAction: &v1.RouteAction{
					Destination: &v1.RouteAction_Single{
						Single: &v1.Destination{
							DestinationType: &v1.Destination_Kube{
								Kube: &v1.KubernetesServiceDestination{
									Ref: &core.ResourceRef{
										Name:      backingSvc.GetName(),
										Namespace: backingSvc.GetNamespace(),
									},
									Port: uint32(backingSvc.Spec.Ports[0].Port),
								},
							},
						},
					},
				},
			}))

			routeStatus := reportsMap.BuildRouteStatus(ctx, route, "")
			Expect(routeStatus).NotTo(BeNil())
			Expect(routeStatus.Parents).To(HaveLen(1))
			By("verifying the route was accepted")
			accepted := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionAccepted))
			Expect(accepted).NotTo(BeNil())
			Expect(accepted.Status).To(Equal(metav1.ConditionTrue))
			Expect(accepted.Reason).To(BeEquivalentTo(gwv1.RouteReasonAccepted))
			By("verifying the route was resolved correctly")
			resolvedRefs := meta.FindStatusCondition(routeStatus.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
			Expect(resolvedRefs).NotTo(BeNil())
			Expect(resolvedRefs.Status).To(Equal(metav1.ConditionTrue))
			Expect(resolvedRefs.Reason).To(BeEquivalentTo(gwv1.RouteReasonResolvedRefs))
		})
	})
	*/
}
