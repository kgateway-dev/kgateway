package reports_test

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

const fake_condition = "kgateway.dev/SomeCondition"

func TestBuildingGatewayStatus(t *testing.T) {
	t.Run("should build all positive conditions with an empty report", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize GatewayReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))
		resolvedRefs := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionResolvedRefs))
		g.Expect(resolvedRefs).NotTo(BeNil())
		g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(resolvedRefs.Reason).To(Equal(string(gwv1.GatewayReasonResolvedRefs)))
	})

	t.Run("should preserve conditions set externally", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Status.Conditions = append(gw.Status.Conditions, metav1.Condition{
			Type:   "gateway.kgateway.dev/SomeCondition",
			Status: metav1.ConditionFalse,
		})
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize GatewayReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(4)) // 3 from the report, 1 from the original status
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))
	})

	t.Run("should preserve listener conditions set externally", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		foreign := metav1.Condition{
			Type:   "gateway.kgateway.dev/SomeCondition",
			Status: metav1.ConditionFalse,
			Reason: "Seeded",
		}
		gw.Status.Listeners = []gwv1.ListenerStatus{{
			Name: "http",
			Conditions: []metav1.Condition{
				foreign,
				// owned by our reporter, so it must be replaced rather than preserved
				{Type: string(gwv1.ListenerConditionAccepted), Status: metav1.ConditionFalse, Reason: "Stale"},
			},
		}}
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize GatewayReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(5), "4 from the report, 1 from the original status")
		g.Expect(meta.FindStatusCondition(status.Listeners[0].Conditions, foreign.Type)).To(HaveValue(Equal(foreign)))
		accepted := meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionAccepted))
		g.Expect(accepted).NotTo(BeNil())
		g.Expect(accepted.Status).To(Equal(metav1.ConditionTrue))
	})

	t.Run("should set insecure frontend validation mode when configured on the default frontend TLS config", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.TLS = &gwv1.GatewayTLSConfig{
			Frontend: &gwv1.FrontendTLSConfig{
				Default: gwv1.TLSConfig{
					Validation: &gwv1.FrontendTLSValidation{
						Mode: gwv1.AllowInsecureFallback,
						CACertificateRefs: []gwv1.ObjectReference{
							{Name: "ca-cert"},
						},
					},
				},
			},
		}

		rm := reports.NewReportMap()
		reporter := reports.NewReporter(&rm)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		condition := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionInsecureFrontendValidationMode))
		g.Expect(condition).NotTo(BeNil())
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal(string(gwv1.GatewayReasonConfigurationChanged)))
	})

	t.Run("should set insecure frontend validation mode when configured via per-port override", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.TLS = &gwv1.GatewayTLSConfig{
			Frontend: &gwv1.FrontendTLSConfig{
				Default: gwv1.TLSConfig{},
				PerPort: []gwv1.TLSPortConfig{
					{
						Port: 8443,
						TLS: gwv1.TLSConfig{
							Validation: &gwv1.FrontendTLSValidation{
								Mode: gwv1.AllowInsecureFallback,
								CACertificateRefs: []gwv1.ObjectReference{
									{Name: "ca-cert"},
								},
							},
						},
					},
				},
			},
		}

		rm := reports.NewReportMap()
		reporter := reports.NewReporter(&rm)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		condition := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionInsecureFrontendValidationMode))
		g.Expect(condition).NotTo(BeNil())
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal(string(gwv1.GatewayReasonConfigurationChanged)))
	})

	t.Run("should remove stale insecure frontend validation mode conditions when insecure fallback is no longer configured", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Status.Conditions = append(gw.Status.Conditions, metav1.Condition{
			Type:   string(gwv1.GatewayConditionInsecureFrontendValidationMode),
			Status: metav1.ConditionTrue,
			Reason: string(gwv1.GatewayReasonConfigurationChanged),
		})

		rm := reports.NewReportMap()
		reporter := reports.NewReporter(&rm)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionInsecureFrontendValidationMode))).To(BeNil())
	})

	t.Run("should correctly set negative gateway conditions from report and not add extra conditions", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		rm := reports.NewReportMap()
		r := reports.NewReporter(&rm)
		r.Gateway(gw).SetCondition(reporter.GatewayCondition{
			Type:   gwv1.GatewayConditionProgrammed,
			Status: metav1.ConditionFalse,
			Reason: gwv1.GatewayReasonAddressNotUsable,
		})
		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		programmed := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionProgrammed))
		g.Expect(programmed.Status).To(Equal(metav1.ConditionFalse))
	})

	t.Run("should correctly set negative listener conditions from report and not add extra conditions", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		rm := reports.NewReportMap()
		r := reports.NewReporter(&rm)
		r.Gateway(gw).Listener(listener()).SetCondition(reporter.ListenerCondition{
			Type:   gwv1.ListenerConditionResolvedRefs,
			Status: metav1.ConditionFalse,
			Reason: gwv1.ListenerReasonInvalidRouteKinds,
		})
		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		gatewayResolvedRefs := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionResolvedRefs))
		g.Expect(gatewayResolvedRefs).NotTo(BeNil())
		g.Expect(gatewayResolvedRefs.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(gatewayResolvedRefs.Reason).To(Equal(string(gwv1.GatewayReasonListenersNotResolved)))

		resolvedRefs := meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionResolvedRefs))
		g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
	})

	t.Run("should preserve an explicit Gateway resolved refs failure", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		rm := reports.NewReportMap()
		r := reports.NewReporter(&rm)
		r.Gateway(gw).SetCondition(reporter.GatewayCondition{
			Type:   gwv1.GatewayConditionResolvedRefs,
			Status: metav1.ConditionFalse,
			Reason: gwv1.GatewayReasonInvalidClientCertificateRef,
		})

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		resolvedRefs := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionResolvedRefs))
		g.Expect(resolvedRefs).NotTo(BeNil())
		g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(resolvedRefs.Reason).To(Equal(string(gwv1.GatewayReasonInvalidClientCertificateRef)))
	})

	t.Run("should not modify LastTransitionTime for existing conditions that have not changed", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize GatewayReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.Gateway(gw)

		status := rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		acceptedCond := meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionAccepted))
		oldTransitionTime := acceptedCond.LastTransitionTime

		gw.Status = *status
		status = rm.BuildGWStatus(*gw, nil)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		acceptedCond = meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionAccepted))
		newTransitionTime := acceptedCond.LastTransitionTime
		g.Expect(newTransitionTime).To(Equal(oldTransitionTime))
	})

	// TODO(Law): add multiple gws/listener tests
	// TODO(Law): add test confirming transitionTime change when status change
}

func TestBuildingRouteStatus(t *testing.T) {
	t.Run("should build all positive route conditions with an empty report", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			obj  client.Object
		}{
			{"regular httproute", httpRoute()},
			{"regular tcproute", tcpRoute()},
			{"regular promoted tlsroute", tlsRouteV1()},
			{"regular tlsroute", tlsRoute()},
			{"regular grpcroute", grpcRoute()},
			{"delegatee route", delegateeRoute()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj := tc.obj

				rm := reports.NewReportMap()

				reporter := reports.NewReporter(&rm)
				fakeTranslate(reporter, obj)
				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))
			})
		}
	})

	t.Run("should preserve conditions set externally", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			obj  client.Object
		}{
			{"regular httproute", httpRoute(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
			{"regular tcproute", tcpRoute(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
			{"regular promoted tlsroute", tlsRouteV1(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
			{"regular tlsroute", tlsRoute(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
			{"regular grpcroute", grpcRoute(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
			{"delegatee route", delegateeRoute(
				metav1.Condition{
					Type: fake_condition,
				},
			)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj := tc.obj

				rm := reports.NewReportMap()

				reporter := reports.NewReporter(&rm)
				fakeTranslate(reporter, obj)
				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(4)) // 3 from the report, 1 from the original status
			})
		}
	})

	t.Run("should not report for parentRefs that belong to other controllers", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			obj  client.Object
		}{
			{"httproute", &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "route",
					Namespace: "default",
				},
				Spec: gwv1.HTTPRouteSpec{
					CommonRouteSpec: gwv1.CommonRouteSpec{
						ParentRefs: []gwv1.ParentReference{
							*parentRef(),
							*otherParentRef(),
						},
					},
				},
				Status: gwv1.HTTPRouteStatus{
					RouteStatus: gwv1.RouteStatus{
						Parents: []gwv1.RouteParentStatus{
							{
								ControllerName: "other.io/controller",
								ParentRef:      *otherParentRef(),
								Conditions: []metav1.Condition{
									{
										Type:   string(gwv1.RouteConditionAccepted),
										Status: metav1.ConditionTrue,
										Reason: string(gwv1.RouteConditionAccepted),
									},
								},
							},
						},
					},
				},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj := tc.obj

				rm := reports.NewReportMap()

				reporter := reports.NewReporter(&rm)

				route := &gwv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "route",
						Namespace: "default",
					},
					Spec: gwv1.HTTPRouteSpec{
						CommonRouteSpec: gwv1.CommonRouteSpec{
							ParentRefs: []gwv1.ParentReference{
								*parentRef(),
								*otherParentRef(),
							},
						},
					},
					Status: gwv1.HTTPRouteStatus{
						RouteStatus: gwv1.RouteStatus{
							Parents: []gwv1.RouteParentStatus{
								{
									ControllerName: "other.io/controller",
									ParentRef:      *otherParentRef(),
									Conditions: []metav1.Condition{
										{
											Type:   string(gwv1.RouteConditionAccepted),
											Status: metav1.ConditionTrue,
											Reason: string(gwv1.RouteConditionAccepted),
										},
									},
								},
							},
						},
					},
				}

				// we only translate our parentRef
				reporter.Route(obj).ParentRef(parentRef())

				status := rm.BuildRouteStatus(route, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				// Only the parentRef we translated. The other controller's parent is not
				// dropped from the object: statussync.MergeRouteParentStatuses re-adds it
				// from its own read of the live status at write time, which is the only
				// place that read is authoritative.
				g.Expect(status.Parents).To(HaveLen(1), "the builder publishes only the parents we own")
				g.Expect(status.Parents[0].ControllerName).To(Equal(gwv1.GatewayController(wellknown.DefaultGatewayControllerName)))
				// 3 default positive conditions for the single parentRef we "translated"
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))
			})
		}
	})

	t.Run("should correctly set negative route conditions from report and not add extra conditions", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			obj       client.Object
			parentRef *gwv1.ParentReference
		}{
			{"regular httproute", httpRoute(), parentRef()},
			{"regular tcproute", tcpRoute(), parentRef()},
			{"regular tlsroute", tlsRoute(), parentRef()},
			{"regular grpcroute", grpcRoute(), parentRef()},
			{"delegatee route", delegateeRoute(), parentRouteRef()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj, parentRef := tc.obj, tc.parentRef

				rm := reports.NewReportMap()
				r := reports.NewReporter(&rm)
				r.Route(obj).ParentRef(parentRef).SetCondition(reporter.RouteCondition{
					Type:   gwv1.RouteConditionResolvedRefs,
					Status: metav1.ConditionFalse,
					Reason: gwv1.RouteReasonBackendNotFound,
				})

				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))

				resolvedRefs := meta.FindStatusCondition(status.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
			})
		}
	})

	t.Run("should filter out multiple negative route conditions of the same type from report", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			obj       client.Object
			parentRef *gwv1.ParentReference
		}{
			{"regular httproute", httpRoute(), parentRef()},
			{"regular tcproute", tcpRoute(), parentRef()},
			{"regular tlsroute", tlsRoute(), parentRef()},
			{"regular grpcroute", grpcRoute(), parentRef()},
			{"delegatee route", delegateeRoute(), parentRouteRef()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj, parentRef := tc.obj, tc.parentRef

				rm := reports.NewReportMap()
				r := reports.NewReporter(&rm)
				r.Route(obj).ParentRef(parentRef).SetCondition(reporter.RouteCondition{
					Type:   gwv1.RouteConditionResolvedRefs,
					Status: metav1.ConditionFalse,
					Reason: gwv1.RouteReasonBackendNotFound,
				})
				r.Route(obj).ParentRef(parentRef).SetCondition(reporter.RouteCondition{
					Type:   gwv1.RouteConditionResolvedRefs,
					Status: metav1.ConditionFalse,
					Reason: gwv1.RouteReasonBackendNotFound,
				})

				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))

				resolvedRefs := meta.FindStatusCondition(status.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
			})
		}
	})

	t.Run("should not modify LastTransitionTime for existing conditions that have not changed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			obj  client.Object
		}{
			{"regular httproute", httpRoute()},
			{"regular tcproute", tcpRoute()},
			{"regular promoted tlsroute", tlsRouteV1()},
			{"regular tlsroute", tlsRoute()},
			{"regular grpcroute", grpcRoute()},
			{"delegatee route", delegateeRoute()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj := tc.obj

				rm := reports.NewReportMap()

				reporter := reports.NewReporter(&rm)
				fakeTranslate(reporter, obj)
				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))

				resolvedRefs := meta.FindStatusCondition(status.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				oldTransitionTime := resolvedRefs.LastTransitionTime

				// Type assert the object to update the Status field based on its type
				switch route := obj.(type) {
				case *gwv1.HTTPRoute:
					route.Status.RouteStatus = *status
				case *gwv1a2.TCPRoute:
					route.Status.RouteStatus = *status
				case *gwv1.TLSRoute:
					route.Status.RouteStatus = *status
				case *gwv1a2.TLSRoute:
					route.Status.RouteStatus = *status
				case *gwv1.GRPCRoute:
					route.Status.RouteStatus = *status
				default:
					t.Fatalf("unsupported route type: %T", obj)
				}

				status = rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(1))
				g.Expect(status.Parents[0].Conditions).To(HaveLen(3))

				resolvedRefs = meta.FindStatusCondition(status.Parents[0].Conditions, string(gwv1.RouteConditionResolvedRefs))
				newTransitionTime := resolvedRefs.LastTransitionTime
				g.Expect(newTransitionTime).To(Equal(oldTransitionTime))
			})
		}
	})

	t.Run("should correctly handle multiple ParentRefs on a route", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			obj  client.Object
		}{
			{"regular HTTPRoute", httpRoute()},
			{"regular TCPRoute", tcpRoute()},
			{"regular promoted tlsroute", tlsRouteV1()},
			{"regular tlsroute", tlsRoute()},
			{"regular grpcroute", grpcRoute()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				obj := tc.obj

				// Add an additional ParentRef to test multiple parent references handling
				switch route := obj.(type) {
				case *gwv1.HTTPRoute:
					route.Spec.ParentRefs = append(route.Spec.ParentRefs, gwv1.ParentReference{
						Name: "additional-gateway",
					})
				case *gwv1a2.TCPRoute:
					route.Spec.ParentRefs = append(route.Spec.ParentRefs, gwv1.ParentReference{
						Name: "additional-gateway",
					})
				case *gwv1.TLSRoute:
					route.Spec.ParentRefs = append(route.Spec.ParentRefs, gwv1.ParentReference{
						Name: "additional-gateway",
					})
				case *gwv1a2.TLSRoute:
					route.Spec.ParentRefs = append(route.Spec.ParentRefs, gwv1.ParentReference{
						Name: "additional-gateway",
					})
				case *gwv1.GRPCRoute:
					route.Spec.ParentRefs = append(route.Spec.ParentRefs, gwv1.ParentReference{
						Name: "additional-gateway",
					})
				default:
					t.Fatalf("unsupported route type: %T", obj)
				}

				rm := reports.NewReportMap()
				reporter := reports.NewReporter(&rm)

				fakeTranslate(reporter, obj)

				status := rm.BuildRouteStatus(obj, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(HaveLen(2))

				// Check that each parent has the correct number of conditions
				for _, parent := range status.Parents {
					g.Expect(parent.Conditions).To(HaveLen(3))
				}
			})
		}
	})

	t.Run("should correctly associate multiple routes with shared and separate listeners", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			route1    client.Object
			route2    client.Object
			listener1 gwv1.Listener
			listener2 gwv1.Listener
		}{
			{
				"HTTPRoutes with shared and separate listeners",
				httpRoute(), httpRoute(),
				gwv1.Listener{Name: "foo-http", Protocol: gwv1.HTTPProtocolType},
				gwv1.Listener{Name: "bar-http", Protocol: gwv1.HTTPProtocolType},
			},
			{
				"TCPRoutes with shared and separate listeners",
				tcpRoute(), tcpRoute(),
				gwv1.Listener{Name: "foo-tcp", Protocol: gwv1.TCPProtocolType},
				gwv1.Listener{Name: "bar-tcp", Protocol: gwv1.TCPProtocolType},
			},
			{
				"promoted TLSRoutes with shared and separate listeners",
				tlsRouteV1(), tlsRouteV1(),
				gwv1.Listener{Name: "foo-tls", Protocol: gwv1.TLSProtocolType},
				gwv1.Listener{Name: "bar-tls", Protocol: gwv1.TLSProtocolType},
			},
			{
				"TLSRoutes with shared and separate listeners",
				tlsRoute(), tlsRoute(),
				gwv1.Listener{Name: "foo-tls", Protocol: gwv1.TLSProtocolType},
				gwv1.Listener{Name: "bar-tls", Protocol: gwv1.TLSProtocolType},
			},
			{
				"GRPCRoutes with shared and separate listeners",
				grpcRoute(), grpcRoute(),
				gwv1.Listener{Name: "foo-grpc", Protocol: gwv1.HTTPProtocolType},
				gwv1.Listener{Name: "bar-grpc", Protocol: gwv1.HTTPProtocolType},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				route1, route2, listener1, listener2 := tc.route1, tc.route2, tc.listener1, tc.listener2

				gw := gw()
				gw.Spec.Listeners = []gwv1.Listener{listener1, listener2}

				// Assign the first listener to the first route's parent ref
				switch r1 := route1.(type) {
				case *gwv1.HTTPRoute:
					r1.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener1.Name))
				case *gwv1a2.TCPRoute:
					r1.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener1.Name))
				case *gwv1.TLSRoute:
					r1.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener1.Name))
				case *gwv1a2.TLSRoute:
					r1.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener1.Name))
				case *gwv1.GRPCRoute:
					r1.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener1.Name))
				}

				// Assign the second listener to the second route's parent ref
				switch r2 := route2.(type) {
				case *gwv1.HTTPRoute:
					r2.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener2.Name))
				case *gwv1a2.TCPRoute:
					r2.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener2.Name))
				case *gwv1.TLSRoute:
					r2.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener2.Name))
				case *gwv1a2.TLSRoute:
					r2.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener2.Name))
				case *gwv1.GRPCRoute:
					r2.Spec.ParentRefs[0].SectionName = new(gwv1.SectionName(listener2.Name))
				}

				rm := reports.NewReportMap()
				reporter := reports.NewReporter(&rm)

				fakeTranslate(reporter, route1)
				fakeTranslate(reporter, route2)

				status1 := rm.BuildRouteStatus(route1, wellknown.DefaultGatewayControllerName)
				status2 := rm.BuildRouteStatus(route2, wellknown.DefaultGatewayControllerName)

				g.Expect(status1).NotTo(BeNil())
				g.Expect(status1.Parents[0].Conditions).To(HaveLen(3))

				g.Expect(status2).NotTo(BeNil())
				g.Expect(status2.Parents[0].Conditions).To(HaveLen(3))
			})
		}
	})
}

func TestHandleRoutesWithMissingParentReferences(t *testing.T) {
	t.Run("should handle routes with missing parent references gracefully", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			route client.Object
		}{
			{"HTTPRoute with missing parent reference", httpRoute()},
			{"TCPRoute with missing parent reference", tcpRoute()},
			{"promoted TLSRoute with missing parent reference", tlsRouteV1()},
			{"TLSRoute with missing parent reference", tlsRoute()},
			{"GRPCRoute with missing parent reference", grpcRoute()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				route := tc.route

				// Remove ParentRefs from the route.
				switch r := route.(type) {
				case *gwv1.HTTPRoute:
					r.Spec.ParentRefs = nil
				case *gwv1a2.TCPRoute:
					r.Spec.ParentRefs = nil
				case *gwv1.TLSRoute:
					r.Spec.ParentRefs = nil
				case *gwv1a2.TLSRoute:
					r.Spec.ParentRefs = nil
				case *gwv1.GRPCRoute:
					r.Spec.ParentRefs = nil
				}

				rm := reports.NewReportMap()
				reporter := reports.NewReporter(&rm)

				fakeTranslate(reporter, route)
				status := rm.BuildRouteStatus(route, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(BeEmpty())
			})
		}
	})
}

func TestClearStaleStatusOnEmptyRouteReportEntry(t *testing.T) {
	t.Run("should clear any stale status on empty route report entry", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			route client.Object
		}{
			{"HTTPRoute with stale status", httpRoute(
				metav1.Condition{Type: fake_condition},
			)},
			{"TCPRoute with stale status", tcpRoute(
				metav1.Condition{Type: fake_condition},
			)},
			{"promoted TLSRoute with stale status", tlsRouteV1(
				metav1.Condition{Type: fake_condition},
			)},
			{"TLSRoute with stale status", tlsRoute(
				metav1.Condition{Type: fake_condition},
			)},
			{"GRPCRoute with stale status", grpcRoute(
				metav1.Condition{Type: fake_condition},
			)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewWithT(t)
				route := tc.route

				rm := reports.NewReportMap()
				reporter := reports.NewReporter(&rm)

				// create empty route entry in report map
				reporter.Route(route)

				status := rm.BuildRouteStatus(route, wellknown.DefaultGatewayControllerName)

				g.Expect(status).NotTo(BeNil())
				g.Expect(status.Parents).To(BeEmpty())
			})
		}
	})
}

func TestBuildingListenerSetStatus(t *testing.T) {
	t.Run("should build all positive conditions with an empty report", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize ListenerSetReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.ListenerSet(wellknown.ListenerSetGVK, ls)

		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))
	})

	t.Run("should preserve conditions set externally", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		meta.SetStatusCondition(&ls.Status.Conditions, metav1.Condition{
			Type:   "gateway.kgateway.dev/SomeCondition",
			Status: metav1.ConditionFalse,
		})
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize ListenerSetReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.ListenerSet(wellknown.ListenerSetGVK, ls)

		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(3)) // 2 from the report, 1 from the original status
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))
	})

	t.Run("should preserve listener conditions set externally", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		foreign := metav1.Condition{
			Type:   "gateway.kgateway.dev/SomeCondition",
			Status: metav1.ConditionFalse,
			Reason: "Seeded",
		}
		ls.Status.Listeners = []gwv1.ListenerEntryStatus{{
			Name:       "http",
			Conditions: []metav1.Condition{foreign},
		}}
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize ListenerSetReporter to mimic translation loop
		reporter.ListenerSet(wellknown.ListenerSetGVK, ls)

		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(5), "4 from the report, 1 from the original status")
		g.Expect(meta.FindStatusCondition(status.Listeners[0].Conditions, foreign.Type)).To(HaveValue(Equal(foreign)))
	})

	t.Run("should correctly set negative gateway conditions from report and not add extra conditions", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		rm := reports.NewReportMap()
		r := reports.NewReporter(&rm)
		r.ListenerSet(wellknown.ListenerSetGVK, ls).SetCondition(reporter.GatewayCondition{
			Type:   gwv1.GatewayConditionProgrammed,
			Status: metav1.ConditionFalse,
			Reason: gwv1.GatewayReasonAddressNotUsable,
		})
		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		programmed := meta.FindStatusCondition(status.Conditions, string(gwv1.GatewayConditionProgrammed))
		g.Expect(programmed.Status).To(Equal(metav1.ConditionFalse))
	})

	t.Run("should correctly set negative listener conditions from report and not add extra conditions", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		rm := reports.NewReportMap()
		r := reports.NewReporter(&rm)
		r.ListenerSet(wellknown.ListenerSetGVK, ls).Listener(listener()).SetCondition(reporter.ListenerCondition{
			Type:   gwv1.ListenerConditionResolvedRefs,
			Status: metav1.ConditionFalse,
			Reason: gwv1.ListenerReasonInvalidRouteKinds,
		})
		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		resolvedRefs := meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionResolvedRefs))
		g.Expect(resolvedRefs.Status).To(Equal(metav1.ConditionFalse))
	})

	t.Run("should not modify LastTransitionTime for existing conditions that have not changed", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		rm := reports.NewReportMap()

		reporter := reports.NewReporter(&rm)
		// initialize ListenerSetReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		reporter.ListenerSet(wellknown.ListenerSetGVK, ls)

		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		acceptedCond := meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionAccepted))
		oldTransitionTime := acceptedCond.LastTransitionTime

		ls.Status = *status
		status = rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(HaveLen(1))
		g.Expect(status.Listeners[0].Conditions).To(HaveLen(4))

		acceptedCond = meta.FindStatusCondition(status.Listeners[0].Conditions, string(gwv1.ListenerConditionAccepted))
		newTransitionTime := acceptedCond.LastTransitionTime
		g.Expect(newTransitionTime).To(Equal(oldTransitionTime))
	})

	t.Run("should not add status for listeners on a rejected listener set", func(t *testing.T) {
		g := NewWithT(t)
		ls := ls()
		rm := reports.NewReportMap()

		r := reports.NewReporter(&rm)
		// initialize ListenerSetReporter to mimic translation loop (i.e. report gets initialized for all GWs)
		r.ListenerSet(wellknown.ListenerSetGVK, ls).SetCondition(reporter.GatewayCondition{
			Type:   gwv1.GatewayConditionAccepted,
			Status: metav1.ConditionFalse,
			Reason: gwv1.GatewayConditionReason(gwv1.ListenerSetReasonNotAllowed),
		})
		r.ListenerSet(wellknown.ListenerSetGVK, ls).SetCondition(reporter.GatewayCondition{
			Type:   gwv1.GatewayConditionProgrammed,
			Status: metav1.ConditionFalse,
			Reason: gwv1.GatewayConditionReason(gwv1.ListenerSetReasonNotAllowed),
		})

		status := rm.BuildListenerSetStatus(wellknown.ListenerSetGVK, *ls)

		g.Expect(status).NotTo(BeNil())
		g.Expect(status.Conditions).To(HaveLen(2))
		g.Expect(status.Listeners).To(BeEmpty())
	})
}

// fakeTranslate mimics the translation loop and reports for the provided route
// along with all parentRefs defined in the route
func fakeTranslate(reporter reporter.Reporter, obj client.Object) {
	// translation will call Route() and ParentRef() for routes it translates out
	// we use the same pattern here to establish reports that would reflect translation
	switch route := obj.(type) {
	case *gwv1.HTTPRoute:
		routeReporter := reporter.Route(route)
		for _, pr := range route.Spec.ParentRefs {
			routeReporter.ParentRef(&pr)
		}
	case *gwv1a2.TCPRoute:
		routeReporter := reporter.Route(route)
		for _, pr := range route.Spec.ParentRefs {
			routeReporter.ParentRef(&pr)
		}
	case *gwv1.TLSRoute:
		routeReporter := reporter.Route(route)
		for _, pr := range route.Spec.ParentRefs {
			routeReporter.ParentRef(&pr)
		}
	case *gwv1a2.TLSRoute:
		routeReporter := reporter.Route(route)
		for _, pr := range route.Spec.ParentRefs {
			routeReporter.ParentRef(&pr)
		}
	case *gwv1.GRPCRoute:
		routeReporter := reporter.Route(route)
		for _, pr := range route.Spec.ParentRefs {
			routeReporter.ParentRef(&pr)
		}
	}
}

func httpRoute(conditions ...metav1.Condition) client.Object {
	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func tcpRoute(conditions ...metav1.Condition) client.Object {
	route := &gwv1a2.TCPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func tlsRoute(conditions ...metav1.Condition) client.Object {
	route := &gwv1a2.TLSRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func tlsRouteV1(conditions ...metav1.Condition) client.Object {
	route := &gwv1.TLSRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func grpcRoute(conditions ...metav1.Condition) client.Object {
	route := &gwv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func parentRef() *gwv1.ParentReference {
	return &gwv1.ParentReference{
		Name: "kgateway-gtw",
	}
}

func otherParentRef() *gwv1.ParentReference {
	return &gwv1.ParentReference{
		Name: "other-gtw",
	}
}

func delegateeRoute(conditions ...metav1.Condition) client.Object {
	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "child-route",
			Namespace: "default",
		},
	}
	route.Spec.CommonRouteSpec.ParentRefs = append(route.Spec.CommonRouteSpec.ParentRefs, *parentRouteRef())
	if len(conditions) > 0 {
		route.Status.Parents = append(route.Status.Parents, gwv1.RouteParentStatus{
			ParentRef:      *parentRouteRef(),
			Conditions:     conditions,
			ControllerName: wellknown.DefaultGatewayControllerName,
		})
	}
	return route
}

func parentRouteRef() *gwv1.ParentReference {
	return &gwv1.ParentReference{
		Group:     new(gwv1.Group("gateway.networking.k8s.io")),
		Kind:      new(gwv1.Kind("HTTPRoute")),
		Name:      "parent-route",
		Namespace: new(gwv1.Namespace("default")),
	}
}

func gw() *gwv1.Gateway {
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "kgateway-gtw",
		},
	}
	gw.Spec.Listeners = append(gw.Spec.Listeners, *listener())
	return gw
}

func listener() *gwv1.Listener {
	return &gwv1.Listener{
		Name: "http",
	}
}

func ls() *gwv1.ListenerSet {
	ls := &gwv1.ListenerSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "test",
		},
	}
	ls.Spec.Listeners = []gwv1.ListenerEntry{
		{
			Name: "http",
		},
	}
	return ls
}

func TestRouteStatusParentsDifferingOnlyByPort(t *testing.T) {
	portRef := func(port gwv1.PortNumber) gwv1.ParentReference {
		return gwv1.ParentReference{
			Group:     new(gwv1.Group("gateway.networking.k8s.io")),
			Kind:      new(gwv1.Kind("Gateway")),
			Namespace: new(gwv1.Namespace("default")),
			Name:      "kgateway-gtw",
			Port:      new(port),
		}
	}
	setAccepted := func(rr reporter.RouteReporter, ref gwv1.ParentReference, status metav1.ConditionStatus, reason gwv1.RouteConditionReason) {
		rr.ParentRef(&ref).SetCondition(reporter.RouteCondition{
			Type:   gwv1.RouteConditionAccepted,
			Status: status,
			Reason: reason,
		})
	}
	acceptedByPort := func(g Gomega, parents []gwv1.RouteParentStatus) map[gwv1.PortNumber]metav1.ConditionStatus {
		g.Expect(parents).To(HaveLen(2))
		out := map[gwv1.PortNumber]metav1.ConditionStatus{}
		for _, p := range parents {
			g.Expect(p.ParentRef.Port).NotTo(BeNil(), "published parentRef should keep its port")
			cond := meta.FindStatusCondition(p.Conditions, string(gwv1.RouteConditionAccepted))
			g.Expect(cond).NotTo(BeNil())
			out[*p.ParentRef.Port] = cond.Status
		}
		return out
	}

	t.Run("spec parentRefs differing only by port keep separate conditions", func(t *testing.T) {
		g := NewWithT(t)
		route := &gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: "route", Namespace: "default"},
			Spec: gwv1.HTTPRouteSpec{CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{portRef(80), portRef(443)},
			}},
		}
		rm := reports.NewReportMap()
		rr := reports.NewReporter(&rm).Route(route)
		setAccepted(rr, portRef(80), metav1.ConditionTrue, gwv1.RouteReasonAccepted)
		setAccepted(rr, portRef(443), metav1.ConditionFalse, gwv1.RouteReasonNoMatchingListenerHostname)

		status := rm.BuildRouteStatus(route, wellknown.DefaultGatewayControllerName)
		g.Expect(acceptedByPort(g, status.Parents)).To(Equal(map[gwv1.PortNumber]metav1.ConditionStatus{
			80:  metav1.ConditionTrue,
			443: metav1.ConditionFalse,
		}))
	})

	t.Run("delegatee route without spec parentRefs keeps ports", func(t *testing.T) {
		g := NewWithT(t)
		route := &gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: "child-route", Namespace: "default"},
		}
		rm := reports.NewReportMap()
		rr := reports.NewReporter(&rm).Route(route)
		setAccepted(rr, portRef(80), metav1.ConditionTrue, gwv1.RouteReasonAccepted)
		setAccepted(rr, portRef(443), metav1.ConditionFalse, gwv1.RouteReasonNoMatchingListenerHostname)

		status := rm.BuildRouteStatus(route, wellknown.DefaultGatewayControllerName)
		g.Expect(acceptedByPort(g, status.Parents)).To(Equal(map[gwv1.PortNumber]metav1.ConditionStatus{
			80:  metav1.ConditionTrue,
			443: metav1.ConditionFalse,
		}))
	})

	t.Run("policy ancestors differing only by port keep separate entries", func(t *testing.T) {
		g := NewWithT(t)
		rm := reports.NewReportMap()
		key := reporter.PolicyKey{Group: "example.com", Kind: "Policy", Namespace: "default", Name: "example"}
		pr := reports.NewReporter(&rm).Policy(key, 1)
		pr.AncestorRef(portRef(80)).SetCondition(reporter.PolicyCondition{
			Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted",
		})
		pr.AncestorRef(portRef(443)).SetCondition(reporter.PolicyCondition{
			Type: "Accepted", Status: metav1.ConditionFalse, Reason: "Pending",
		})

		status := rm.BuildPolicyStatus(key, "example-controller", gwv1.PolicyStatus{})
		g.Expect(status.Ancestors).To(HaveLen(2))
		byPort := map[gwv1.PortNumber]metav1.ConditionStatus{}
		for _, a := range status.Ancestors {
			g.Expect(a.AncestorRef.Port).NotTo(BeNil(), "published ancestorRef should keep its port")
			cond := meta.FindStatusCondition(a.Conditions, "Accepted")
			g.Expect(cond).NotTo(BeNil())
			byPort[*a.AncestorRef.Port] = cond.Status
		}
		g.Expect(byPort).To(Equal(map[gwv1.PortNumber]metav1.ConditionStatus{
			80:  metav1.ConditionTrue,
			443: metav1.ConditionFalse,
		}))
	})
}
