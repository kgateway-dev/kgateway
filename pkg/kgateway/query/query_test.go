package query_test

import (
	"context"
	"testing"
	"time"

	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	"istio.io/istio/pkg/test"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	. "github.com/onsi/gomega"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	sdk "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

//go:generate go tool go.uber.org/mock/mockgen -destination mocks/mock_queries.go -package mocks github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query GatewayQueries

func TestQuery(t *testing.T) {
	t.Run("GetSecretRef", func(t *testing.T) {
		t.Run("should get secret from different ns if we have a ref grant", func(t *testing.T) {
			g := NewWithT(t)
			rg := refGrantSecret()
			gq := newQueries(t, secret("default2"), rg)
			ref := gwv1.SecretObjectReference{
				Name:      "foo",
				Namespace: nsptr("default2"),
			}
			fromGk := schema.GroupKind{
				Group: gwv1.GroupName,
				Kind:  "Gateway",
			}
			backend, err := gq.GetSecretForRef(krt.TestingDummyContext{}, context.Background(), fromGk, "default", ref)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(backend).NotTo(BeNil())
			g.Expect(backend.GetName()).To(Equal("foo"))
			g.Expect(backend.GetNamespace()).To(Equal("default2"))
		})
	})

	t.Run("Get Routes", func(t *testing.T) {
		t.Run("should get http routes for listener", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
				},
			}
			hr := httpRoute()
			hr.Spec.ParentRefs = []gwv1.ParentReference{
				{
					Name: "test",
				},
			}

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Error).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(HaveLen(1))
		})

		t.Run("should get http routes in other ns for listener", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			all := gwv1.NamespacesFromAll
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Namespaces: &gwv1.RouteNamespaces{
							From: &all,
						},
					},
				},
			}
			hr := httpRoute()
			hr.Namespace = "default2"
			hr.Spec.ParentRefs = []gwv1.ParentReference{
				{
					Name:      "test",
					Namespace: nsptr("default"),
				},
			}

			gq := newQueries(t, hr)

			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Error).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(HaveLen(1))
		})

		t.Run("should ignore http routes for wrong kind", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
				},
			}
			hr := httpRoute()
			hr.Spec.ParentRefs = []gwv1.ParentReference{
				{
					Name:  "test",
					Group: new(gwv1.Group("")),
					Kind:  new(gwv1.Kind("Service")),
				},
			}

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
		})

		t.Run("should error with invalid label selector", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			selector := gwv1.NamespacesFromSelector
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Namespaces: &gwv1.RouteNamespaces{
							From:     &selector,
							Selector: nil,
						},
					},
				},
			}
			hr := httpRoute()
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Error).To(MatchError("selector must be set"))
		})

		t.Run("should error when listeners do not allow route", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
					},
				},
				{
					Name:     "foo2",
					Protocol: gwv1.HTTPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind2"}},
					},
				},
			}
			hr := httpRoute()
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNotAllowedByListeners))
			g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNotAllowedByListeners))
			g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(hr.Spec.ParentRefs[0]))
		})

		t.Run("should NOT error when one listener allows route", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
					},
				},
				{
					Name:     "foo2",
					Protocol: gwv1.HTTPProtocolType,
				},
			}
			hr := httpRoute()
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo2").Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gwWithListener, "foo2").Error).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Error).NotTo(HaveOccurred())
		})

		t.Run("should error when listeners don't match route", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
				},
				{
					Name:     "bar",
					Protocol: gwv1.HTTPProtocolType,
					Port:     81,
				},
			}
			hr := httpRoute()
			var port gwv1.PortNumber = 1234
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
				Port: &port,
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingParent))
			g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingParent))
			g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(hr.Spec.ParentRefs[0]))
		})

		t.Run("should NOT error when one listener match route", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
				},
				{
					Name:     "foo2",
					Protocol: gwv1.HTTPProtocolType,
					Port:     81,
				},
			}
			hr := httpRoute()
			var port gwv1.PortNumber = 81
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
				Port: &port,
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo2").Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(BeEmpty())
		})

		t.Run("should error when listeners hostnames don't intersect", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			var hostname gwv1.Hostname = "foo.com"
			var hostname2 gwv1.Hostname = "foo2.com"
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
					Hostname: &hostname,
				},
				{
					Name:     "foo2",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
					Hostname: &hostname2,
				},
			}
			hr := httpRoute()
			hr.Spec.Hostnames = append(hr.Spec.Hostnames, "bar.com")
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingListenerHostname))
			g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingListenerHostname))
			g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(hr.Spec.ParentRefs[0]))
		})

		t.Run("should NOT error when one listener hostname do intersect", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			var hostname gwv1.Hostname = "foo.com"
			var hostname2 gwv1.Hostname = "bar.com"
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
					Hostname: &hostname,
				},
				{
					Name:     "foo2",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
					Hostname: &hostname2,
				},
			}
			hr := httpRoute()
			hr.Spec.Hostnames = append(hr.Spec.Hostnames, "bar.com")
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gwWithListener, "foo2").Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(BeEmpty())
		})

		t.Run("should error for one parent ref but not the other", func(t *testing.T) {
			g := NewWithT(t)
			gwWithListener := gw()
			var hostname gwv1.Hostname = "foo.com"
			gwWithListener.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo",
					Protocol: gwv1.HTTPProtocolType,
					Port:     80,
					Hostname: &hostname,
				},
			}
			hr := httpRoute()
			var badPort gwv1.PortNumber = 81
			hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
				Port: &badPort,
			}, gwv1.ParentReference{
				Name: gwv1.ObjectName(gwWithListener.Name),
			})

			gq := newQueries(t, hr)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes[0].ParentRef).To(Equal(gwv1.ParentReference{
				Name: hr.Spec.ParentRefs[1].Name,
			}))
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingParent))
			g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingParent))
			g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(hr.Spec.ParentRefs[0]))
		})

		t.Run("test host intersection", func(t *testing.T) {
			expectHostnamesToMatch := func(t *testing.T, lh string, rh []string, expectedHostnames ...string) {
				t.Helper()
				g := NewWithT(t)
				gwWithListener := gw()
				gwWithListener.Spec.Listeners = []gwv1.Listener{
					{
						Name:     "foo",
						Protocol: gwv1.HTTPProtocolType,
					},
				}
				if lh != "" {
					h := gwv1.Hostname(lh)
					gwWithListener.Spec.Listeners[0].Hostname = &h
				}

				hr := httpRoute()
				for _, h := range rh {
					hr.Spec.Hostnames = append(hr.Spec.Hostnames, gwv1.Hostname(h))
				}
				hr.Spec.ParentRefs = append(hr.Spec.ParentRefs, gwv1.ParentReference{
					Name: gwv1.ObjectName(gwWithListener.Name),
				})

				gq := newQueries(t, hr)
				routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gwWithListener})

				g.Expect(err).NotTo(HaveOccurred())
				if expectedHostnames == nil {
					expectedHostnames = []string{}
				}
				g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes[0].Hostnames()).To(Equal(expectedHostnames))
			}

			t.Run("should work with identical names", func(t *testing.T) {
				expectHostnamesToMatch(t, "foo.com", []string{"foo.com"}, "foo.com")
			})
			t.Run("should work with specific listeners and prefix http", func(t *testing.T) {
				expectHostnamesToMatch(t, "bar.foo.com", []string{"*.foo.com", "foo.com", "example.com"}, "bar.foo.com")
			})
			t.Run("should work with prefix listeners and specific http", func(t *testing.T) {
				expectHostnamesToMatch(t, "*.foo.com", []string{"bar.foo.com", "foo.com", "far.foo.com", "blah.com"}, "bar.foo.com", "far.foo.com")
			})
			t.Run("should prefer the more specific wildcard hostname", func(t *testing.T) {
				expectHostnamesToMatch(t, "*.example.com", []string{"*.com"}, "*.example.com")
			})
			t.Run("should keep the more specific wildcard route hostname", func(t *testing.T) {
				expectHostnamesToMatch(t, "*.com", []string{"*.example.com"}, "*.example.com")
			})
			t.Run("should work with catch all listener hostname", func(t *testing.T) {
				expectHostnamesToMatch(t, "", []string{"foo.com", "blah.com"}, "foo.com", "blah.com")
			})
			t.Run("should work with catch all http hostname", func(t *testing.T) {
				expectHostnamesToMatch(t, "foo.com", nil, "foo.com")
			})
			t.Run("should work with listener prefix and catch all http hostname", func(t *testing.T) {
				expectHostnamesToMatch(t, "*.foo.com", nil, "*.foo.com")
			})
			t.Run("should work with double catch all", func(t *testing.T) {
				expectHostnamesToMatch(t, "", nil)
			})
		})

		t.Run("should match TCPRoutes for Listener", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
				},
			}

			tcpRoute := tcpRoute(gw.Namespace)
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Error).NotTo(HaveOccurred())
		})

		t.Run("should get TCPRoutes in other namespace for listener", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Namespaces: &gwv1.RouteNamespaces{
							From: new(gwv1.NamespacesFromAll),
						},
					},
				},
			}

			tcpRoute := tcpRoute("other-ns")
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name:      gwv1.ObjectName(gw.Name),
							Namespace: new(gwv1.Namespace(gw.Namespace)),
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)

			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gw, "foo-tcp").Error).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gw, "foo-tcp").Routes).To(HaveLen(1))
		})

		t.Run("should error when listeners don't match TCPRoute", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
					Port:     8080,
				},
				{
					Name:     "bar-tcp",
					Protocol: gwv1.TCPProtocolType,
					Port:     8081,
				},
			}

			tcpRoute := tcpRoute(gw.Namespace)
			var badPort gwv1.PortNumber = 9999
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
							Port: &badPort,
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(HaveLen(1))
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingParent))
			g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingParent))
			g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(tcpRoute.Spec.ParentRefs[0]))
		})

		t.Run("should error when listener does not allow TCPRoute kind", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
					},
				},
			}

			tcpRoute := tcpRoute(gw.Namespace)
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)

			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(HaveLen(1))
			g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNotAllowedByListeners))
		})

		t.Run("should allow TCPRoute for one listener", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.TCPRouteKind}},
					},
				},
				{
					Name:     "bar",
					Protocol: gwv1.TCPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
					},
				},
			}

			tcpRoute := tcpRoute(gw.Namespace)
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)

			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gw, "foo-tcp").Routes).To(HaveLen(1))
			g.Expect(routes.GetListenerResult(gw, "bar").Routes).To(BeEmpty())
		})

		t.Run("should allow TCPRoute for a TCP listener when AllowedRoutes kind omits group", func(t *testing.T) {
			g := NewWithT(t)
			gw := gw()
			gw.Spec.Listeners = []gwv1.Listener{
				{
					Name:     "foo-tcp",
					Protocol: gwv1.TCPProtocolType,
					AllowedRoutes: &gwv1.AllowedRoutes{
						Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.TCPRouteKind}},
					},
				},
			}

			tcpRoute := tcpRoute(gw.Namespace)
			tcpRoute.Spec = gwv1a2.TCPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
						},
					},
				},
			}

			gq := newQueries(t, tcpRoute)
			routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes.RouteErrors).To(BeEmpty())
			g.Expect(routes.GetListenerResult(gw, "foo-tcp").Error).NotTo(HaveOccurred())
			g.Expect(routes.GetListenerResult(gw, "foo-tcp").Routes).To(HaveLen(1))
		})
	})

	t.Run("should match TLSRoutes for Listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
			},
		}

		tlsRoute := &gwv1a2.TLSRoute{
			TypeMeta: metav1.TypeMeta{
				Kind:       wellknown.TLSRouteKind,
				APIVersion: gwv1a2.GroupVersion.String(),
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-tls-route",
				Namespace: gw.Namespace,
			},
			Spec: gwv1a2.TLSRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{
						{
							Name: gwv1.ObjectName(gw.Name),
						},
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Error).NotTo(HaveOccurred())
	})

	t.Run("should get TLSRoutes in other namespace for listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Namespaces: &gwv1.RouteNamespaces{
						From: new(gwv1.NamespacesFromAll),
					},
				},
			},
		}

		tlsRoute := tlsRoute("other-ns")
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName(gw.Name),
						Namespace: new(gwv1.Namespace(gw.Namespace)),
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-tls").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-tls").Routes).To(HaveLen(1))
	})

	t.Run("should error when listeners don't match TLSRoute", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
				Port:     8080,
			},
			{
				Name:     "bar-tls",
				Protocol: gwv1.TLSProtocolType,
				Port:     8081,
			},
		}

		tlsRoute := tlsRoute(gw.Namespace)
		var badPort gwv1.PortNumber = 9999
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
						Port: &badPort,
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(HaveLen(1))
		g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingParent))
		g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingParent))
		g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(tlsRoute.Spec.ParentRefs[0]))
	})

	t.Run("should error when listener does not allow TLSRoute kind", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
				},
			},
		}

		tlsRoute := tlsRoute(gw.Namespace)
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(HaveLen(1))
		g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNotAllowedByListeners))
	})

	t.Run("should allow TLSRoute for one listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.TLSRouteKind}},
				},
			},
			{
				Name:     "bar",
				Protocol: gwv1.TLSProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
				},
			},
		}

		tlsRoute := tlsRoute(gw.Namespace)
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(gw, "foo-tls").Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(gw, "bar").Routes).To(BeEmpty())
	})

	t.Run("should reject TCPRoute for a passthrough TLS listener with mixed allowed kinds", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		mode := gwv1.TLSModePassthrough
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls",
				Protocol: gwv1.TLSProtocolType,
				TLS: &gwv1.ListenerTLSConfig{
					Mode: &mode,
				},
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{
						{Kind: wellknown.TCPRouteKind},
						{Kind: wellknown.TLSRouteKind},
					},
				},
			},
		}

		tcpRoute := tcpRoute(gw.Namespace)
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, tcpRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(HaveLen(1))
		g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNotAllowedByListeners))
	})

	t.Run("should allow TCPRoute for a terminated TLS listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		mode := gwv1.TLSModeTerminate
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls-terminate",
				Protocol: gwv1.TLSProtocolType,
				TLS: &gwv1.ListenerTLSConfig{
					Mode: &mode,
				},
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.TCPRouteKind}},
				},
			},
		}

		tcpRoute := tcpRoute(gw.Namespace)
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, tcpRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(gw, "foo-tls-terminate").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-tls-terminate").Routes).To(HaveLen(1))
	})

	t.Run("should allow TLSRoute for a terminated TLS listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		mode := gwv1.TLSModeTerminate
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-tls-terminate",
				Protocol: gwv1.TLSProtocolType,
				TLS: &gwv1.ListenerTLSConfig{
					Mode: &mode,
				},
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.TLSRouteKind}},
				},
			},
		}

		tlsRoute := tlsRoute(gw.Namespace)
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, tlsRoute)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(gw, "foo-tls-terminate").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-tls-terminate").Routes).To(HaveLen(1))
	})

	// GRPCRoute Tests
	t.Run("should match GRPCRoutes for Listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-grpc",
				Protocol: gwv1.HTTPProtocolType, // GRPCRoute attaches to HTTP/HTTPS listeners
			},
		}

		gr := grpcRoute(gw.Namespace)
		gr.Spec = gwv1.GRPCRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, gr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(gw, string(gw.Spec.Listeners[0].Name)).Error).NotTo(HaveOccurred())
	})

	t.Run("should get GRPCRoutes in other namespace for listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-grpc",
				Protocol: gwv1.HTTPProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Namespaces: &gwv1.RouteNamespaces{
						From: new(gwv1.NamespacesFromAll),
					},
				},
			},
		}

		gr := grpcRoute("other-ns")
		gr.Spec = gwv1.GRPCRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName(gw.Name),
						Namespace: new(gwv1.Namespace(gw.Namespace)),
					},
				},
			},
		}

		gq := newQueries(t, gr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-grpc").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gw, "foo-grpc").Routes).To(HaveLen(1))
	})

	t.Run("should error when listeners don't match GRPCRoute", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-grpc",
				Protocol: gwv1.HTTPProtocolType,
				Port:     8080,
			},
			{
				Name:     "bar-grpc",
				Protocol: gwv1.HTTPProtocolType,
				Port:     8081,
			},
		}

		gr := grpcRoute(gw.Namespace)
		var badPort gwv1.PortNumber = 9999
		gr.Spec = gwv1.GRPCRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
						Port: &badPort,
					},
				},
			},
		}

		gq := newQueries(t, gr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(HaveLen(1))
		g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNoMatchingParent))
		g.Expect(routes.RouteErrors[0].Error.Reason).To(Equal(gwv1.RouteReasonNoMatchingParent))
		g.Expect(routes.RouteErrors[0].ParentRef).To(Equal(gr.Spec.ParentRefs[0]))
	})

	t.Run("should error when listener does not allow GRPCRoute kind", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-grpc",
				Protocol: gwv1.HTTPProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
				},
			},
		}

		gr := grpcRoute(gw.Namespace)
		gr.Spec = gwv1.GRPCRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, gr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(HaveLen(1))
		g.Expect(routes.RouteErrors[0].Error.E).To(MatchError(query.ErrNotAllowedByListeners))
	})

	t.Run("should allow GRPCRoute for one listener", func(t *testing.T) {
		g := NewWithT(t)
		gw := gw()
		gw.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo-grpc",
				Protocol: gwv1.HTTPProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: wellknown.GRPCRouteKind}},
				},
			},
			{
				Name:     "bar",
				Protocol: gwv1.HTTPProtocolType,
				AllowedRoutes: &gwv1.AllowedRoutes{
					Kinds: []gwv1.RouteGroupKind{{Kind: "FakeKind"}},
				},
			},
		}

		gr := grpcRoute(gw.Namespace)
		gr.Spec = gwv1.GRPCRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name: gwv1.ObjectName(gw.Name),
					},
				},
			},
		}

		gq := newQueries(t, gr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &ir.Gateway{Obj: gw})

		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(gw, "foo-grpc").Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(gw, "bar").Routes).To(BeEmpty())
	})

	t.Run("should get http routes for a consolidated gateway", func(t *testing.T) {
		g := NewWithT(t)
		gwWithListener := gw()
		gwWithListener.Spec.Listeners = []gwv1.Listener{
			{
				Name:     "foo",
				Protocol: gwv1.HTTPProtocolType,
			},
		}
		allNamespaces := gwv1.NamespacesFromAll
		gwWithListener.Spec.AllowedListeners = &gwv1.AllowedListeners{
			Namespaces: &gwv1.ListenerNamespaces{
				From: &allNamespaces,
			},
		}

		lsWithListener := ls()
		gwHR := httpRoute()
		gwHR.Spec.ParentRefs = []gwv1.ParentReference{
			{
				Name: "test",
			},
		}

		lsHR := httpRoute()
		lsHR.Name = "ls-route"
		lsKind := gwv1.Kind(wellknown.XListenerSetKind)
		lsGroup := gwv1.Group(wellknown.XListenerSetGroup)
		lsHR.Spec.ParentRefs = []gwv1.ParentReference{
			{
				Kind:  &lsKind,
				Group: &lsGroup,
				Name:  "ls",
			},
		}

		irGW := ir.Gateway{
			Obj: gwWithListener,
			AllowedListenerSets: map[schema.GroupVersionKind]ir.ListenerSets{
				wellknown.XListenerSetGVK: []ir.ListenerSet{listenerSetIR(wellknown.XListenerSetGVK, lsWithListener)},
			},
		}

		gq := newQueries(t, gwHR, lsHR)

		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &irGW)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(gwWithListener, "foo").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(gwWithListener, "foo").Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(lsWithListener, "bar").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(lsWithListener, "bar").Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(lsWithListener, string(lsWithListener.Spec.Listeners[0].Name)).Routes[0].GetName()).To(Equal("ls-route"))
	})

	t.Run("should get tls routes for a consolidated gateway with promoted ListenerSet", func(t *testing.T) {
		g := NewWithT(t)
		gwWithListener := gw()
		gwWithListener.Spec.Listeners = []gwv1.Listener{}
		allNamespaces := gwv1.NamespacesFromAll
		gwWithListener.Spec.AllowedListeners = &gwv1.AllowedListeners{
			Namespaces: &gwv1.ListenerNamespaces{
				From: &allNamespaces,
			},
		}

		lsWithListener := &gwv1.ListenerSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "tls-ls",
			},
			Spec: gwv1.ListenerSetSpec{
				Listeners: []gwv1.ListenerEntry{
					{
						Name:     "tls-bar",
						Protocol: gwv1.TLSProtocolType,
						Port:     8444,
					},
				},
				ParentRef: gwv1.ParentGatewayReference{
					Name: gwv1.ObjectName(gwWithListener.Name),
				},
			},
		}
		lsWithListener.SetGroupVersionKind(wellknown.ListenerSetGVK)

		tlsr := tlsRoute(lsWithListener.Namespace)
		lsKind := gwv1.Kind(wellknown.ListenerSetKind)
		lsGroup := gwv1.Group(wellknown.ListenerSetGroup)
		lsSection := gwv1.SectionName(lsWithListener.Spec.Listeners[0].Name)
		lsHostname := gwv1.Hostname("with-routes.example.com")
		tlsr.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Kind:        &lsKind,
						Group:       &lsGroup,
						Name:        gwv1.ObjectName(lsWithListener.Name),
						SectionName: &lsSection,
					},
				},
			},
			Hostnames: []gwv1a2.Hostname{gwv1a2.Hostname(lsHostname)},
		}

		irGW := ir.Gateway{
			Obj: gwWithListener,
			AllowedListenerSets: map[schema.GroupVersionKind]ir.ListenerSets{
				wellknown.ListenerSetGVK: []ir.ListenerSet{listenerSetIR(wellknown.ListenerSetGVK, lsWithListener)},
			},
		}

		gq := newQueries(t, tlsr)
		routes, err := gq.GetRoutesForGateway(krt.TestingDummyContext{}, context.Background(), &irGW)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(routes.RouteErrors).To(BeEmpty())
		g.Expect(routes.GetListenerResult(lsWithListener, "tls-bar").Error).NotTo(HaveOccurred())
		g.Expect(routes.GetListenerResult(lsWithListener, "tls-bar").Routes).To(HaveLen(1))
		g.Expect(routes.GetListenerResult(lsWithListener, "tls-bar").Routes[0].GetName()).To(Equal(tlsr.Name))
	})
}

func refGrantSecret() *gwv1b1.ReferenceGrant {
	return &gwv1b1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default2",
			Name:      "foo",
		},
		Spec: gwv1b1.ReferenceGrantSpec{
			From: []gwv1b1.ReferenceGrantFrom{
				{
					Group:     gwv1.Group("gateway.networking.k8s.io"),
					Kind:      gwv1.Kind("Gateway"),
					Namespace: gwv1.Namespace("default"),
				},
			},
			To: []gwv1b1.ReferenceGrantTo{
				{
					Group: gwv1.Group("core"),
					Kind:  gwv1.Kind("Secret"),
				},
			},
		},
	}
}

func httpRoute() *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.HTTPRouteKind,
			APIVersion: gwv1.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "test",
		},
	}
}

func gw() *gwv1.Gateway {
	gw := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "test",
		},
	}
	gw.SetGroupVersionKind(wellknown.GatewayGVK)
	return gw
}

func secret(ns string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "foo",
		},
	}
}

func tcpRoute(ns string) *gwv1a2.TCPRoute {
	return &gwv1a2.TCPRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.TCPRouteKind,
			APIVersion: gwv1a2.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-tcp-route",
			Namespace: ns,
		},
	}
}

func tlsRoute(ns string) *gwv1a2.TLSRoute {
	return &gwv1a2.TLSRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.TLSRouteKind,
			APIVersion: gwv1a2.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-tls-route",
			Namespace: ns,
		},
	}
}

func grpcRoute(ns string) *gwv1.GRPCRoute {
	return &gwv1.GRPCRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.GRPCRouteKind,
			APIVersion: gwv1.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-grpc-route",
			Namespace: ns,
		},
	}
}

func nsptr(s string) *gwv1.Namespace {
	var ns gwv1.Namespace = gwv1.Namespace(s)
	return &ns
}

var SvcGk = schema.GroupKind{
	Group: corev1.GroupName,
	Kind:  "Service",
}

func newQueries(t test.Failer, initObjs ...client.Object) query.GatewayQueries {
	var anys []any
	for _, obj := range initObjs {
		anys = append(anys, obj)
	}
	mock := krttest.NewMock(t, anys)
	services := krttest.GetMockCollection[*corev1.Service](mock)
	refgrants := krtcollections.NewRefGrantIndex(krttest.GetMockCollection[*gwv1b1.ReferenceGrant](mock), apisettings.ReferenceGrantPermissive)

	policies := krtcollections.NewPolicyIndex(krtutil.KrtOptions{}, sdk.ContributesPolicies{}, apisettings.Settings{})
	upstreams := krtcollections.NewBackendIndex(krtutil.KrtOptions{}, policies, refgrants)
	upstreams.AddBackends(SvcGk, k8sUpstreams(services))

	httproutes := krttest.GetMockCollection[*gwv1.HTTPRoute](mock)
	tcpproutes := krttest.GetMockCollection[*gwv1a2.TCPRoute](mock)
	tlsroutes := krttest.GetMockCollection[*gwv1a2.TLSRoute](mock)
	grpcroutes := krttest.GetMockCollection[*gwv1.GRPCRoute](mock)
	rtidx := krtcollections.NewRoutesIndex(krtutil.KrtOptions{}, httproutes, grpcroutes, tcpproutes, tlsroutes, policies, upstreams, refgrants, apisettings.Settings{})
	services.WaitUntilSynced(nil)

	secretsCol := map[schema.GroupKind]krt.Collection[ir.Secret]{
		corev1.SchemeGroupVersion.WithKind("Secret").GroupKind(): krt.NewCollection(krttest.GetMockCollection[*corev1.Secret](mock), func(kctx krt.HandlerContext, i *corev1.Secret) *ir.Secret {
			res := ir.Secret{
				ObjectSource: ir.ObjectSource{
					Group:     "",
					Kind:      "Secret",
					Namespace: i.Namespace,
					Name:      i.Name,
				},
				Obj:  i,
				Data: i.Data,
			}
			return &res
		}),
	}
	secrets := krtcollections.NewSecretIndex(secretsCol, refgrants)
	nsCol := krtcollections.NewNamespaceCollectionFromCol(context.Background(), krttest.GetMockCollection[*corev1.Namespace](mock), krtutil.KrtOptions{})

	commonCols := &collections.CommonCollections{
		Routes: rtidx, Secrets: secrets, Namespaces: nsCol,
	}

	for !rtidx.HasSynced() || !refgrants.HasSynced() || !secrets.HasSynced() || !upstreams.HasSynced() {
		time.Sleep(time.Second / 10)
	}
	return query.NewData(commonCols)
}

func k8sUpstreams(services krt.Collection[*corev1.Service]) krt.Collection[ir.BackendObjectIR] {
	return krt.NewManyCollection(services, func(kctx krt.HandlerContext, svc *corev1.Service) []ir.BackendObjectIR {
		uss := []ir.BackendObjectIR{}

		for _, port := range svc.Spec.Ports {
			backend := ir.NewBackendObjectIR(ir.ObjectSource{
				Kind:      SvcGk.Kind,
				Group:     SvcGk.Group,
				Namespace: svc.Namespace,
				Name:      svc.Name,
			}, port.Port, "", "")
			backend.Obj = svc
			uss = append(uss, backend)
		}
		return uss
	})
}

func ls() *gwv1.ListenerSet {
	ls := &gwv1.ListenerSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "ls",
		},
		Spec: gwv1.ListenerSetSpec{
			Listeners: []gwv1.ListenerEntry{
				{
					Name:     "bar",
					Protocol: gwv1.HTTPProtocolType,
				},
			},
			ParentRef: gwv1.ParentGatewayReference{
				Name: "test",
			},
		},
	}
	ls.SetGroupVersionKind(wellknown.XListenerSetGVK)
	return ls
}

// listenerSetIR builds the IR of a ListenerSet read as the given kind. The object itself carries
// no TypeMeta, as when it comes from a typed informer.
func listenerSetIR(gvk schema.GroupVersionKind, ls *gwv1.ListenerSet) ir.ListenerSet {
	return ir.ListenerSet{
		ObjectSource: ir.ObjectSource{Group: gvk.Group, Kind: gvk.Kind, Namespace: ls.Namespace, Name: ls.Name},
		Version:      gvk.Version,
		Obj:          ls,
	}
}
