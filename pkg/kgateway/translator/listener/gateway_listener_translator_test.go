package listener_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onsi/gomega/types"
	"go.uber.org/mock/gomock"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8scert "k8s.io/client-go/util/cert"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/api/annotations"
	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query/mocks"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/listener"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/reports"
)

// listenerFixture holds the per-test state: a Gateway with one listener, its
// reporters, and an empty MergedListeners backed by mock queries.
type listenerFixture struct {
	ctx              context.Context
	gwListener       gwv1.Listener
	gateway          *gwv1.Gateway
	listenerReporter reporter.ListenerReporter
	statusReporter   reporter.Reporter
	ml               *listener.MergedListeners
	queries          *mocks.MockGatewayQueries
}

func newListenerFixture(t *testing.T, gwListener gwv1.Listener) *listenerFixture {
	t.Helper()
	queries := mocks.NewMockGatewayQueries(gomock.NewController(t))
	f := &listenerFixture{
		ctx:        context.Background(),
		gwListener: gwListener,
		gateway: &gwv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{Name: "test-gateway", Namespace: "default"},
		},
		queries: queries,
		ml: &listener.MergedListeners{
			Listeners: []*listener.MergedListener{},
			Queries:   queries,
		},
	}
	rm := reports.NewReportMap()
	f.statusReporter = reports.NewReporter(&rm)
	f.listenerReporter = f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener)
	return f
}

func tcpTestListener() gwv1.Listener {
	return gwv1.Listener{
		Name:     "foo-tcp",
		Protocol: gwv1.TCPProtocolType,
		Port:     8080,
	}
}

func tlsTestListener() gwv1.Listener {
	return gwv1.Listener{
		Name:     "foo-tls",
		Protocol: gwv1.TLSProtocolType,
		Port:     443,
		Hostname: new(gwv1.Hostname("example.com")),
	}
}

var testTLSSecretRef = gwv1.SecretObjectReference{Name: "test-secret"}

// terminatedTLSTestListener is a TLS listener in Terminate mode, which carries TCPRoutes.
func terminatedTLSTestListener() gwv1.Listener {
	return gwv1.Listener{
		Name:     "foo-tls-tcproute",
		Protocol: gwv1.TLSProtocolType,
		Port:     8443,
		Hostname: new(gwv1.Hostname("example.com")),
		TLS: &gwv1.ListenerTLSConfig{
			Mode:            new(gwv1.TLSModeTerminate),
			CertificateRefs: []gwv1.SecretObjectReference{testTLSSecretRef},
		},
	}
}

func testGatewayParentRefs() []gwv1.ParentReference {
	return []gwv1.ParentReference{
		{
			Name:      gwv1.ObjectName("test-gateway"),
			Namespace: new(gwv1.Namespace("default")),
			Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
		},
	}
}

func terminatedTLSBackendRefs() []gwv1.BackendRef {
	return []gwv1.BackendRef{
		{
			BackendObjectReference: gwv1.BackendObjectReference{
				Name:      "backend-svc1",
				Namespace: new(gwv1.Namespace("default")),
				Port:      new(gwv1.PortNumber(3001)),
			},
		},
	}
}

// expectTLSSecret makes the mock queries return a self-signed certificate for testTLSSecretRef.
func expectTLSSecret(t *testing.T, queries *mocks.MockGatewayQueries) *gomock.Call {
	t.Helper()
	certPEM, keyPEM, err := k8scert.GenerateSelfSignedCertKey("example.com", nil, nil)
	NewWithT(t).Expect(err).NotTo(HaveOccurred())

	return queries.EXPECT().
		GetSecretForRef(
			gomock.Any(),
			gomock.Any(),
			wellknown.GatewayGVK.GroupKind(),
			"default",
			gomock.Eq(testTLSSecretRef),
		).
		Return(&ir.Secret{
			ObjectSource: ir.ObjectSource{
				Group:     "",
				Kind:      "Secret",
				Namespace: "default",
				Name:      string(testTLSSecretRef.Name),
			},
			Data: map[string][]byte{
				corev1.TLSCertKey:       certPEM,
				corev1.TLSPrivateKeyKey: keyPEM,
			},
		}, nil)
}

func findProgrammedCondition(conds []metav1.Condition) *metav1.Condition {
	for i := range conds {
		if conds[i].Type == conditions.KgatewayConditionProgrammed {
			return &conds[i]
		}
	}
	return nil
}

func lisToIr(l gwv1.Listener) ir.Listener {
	return ir.Listener{
		Listener: l,
		Parent: &gwv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "gw",
				Namespace: "default",
			},
		},
	}
}

func tcpToIr(tcpRoute *gwv1a2.TCPRoute) *ir.TcpRouteIR {
	routeir := &ir.TcpRouteIR{
		ObjectSource: ir.ObjectSource{
			Namespace: tcpRoute.Namespace,
			Name:      tcpRoute.Name,
			Kind:      "TCPRoute",
			Group:     gwv1.GroupVersion.Group,
		},
		SourceObject: tcpRoute,
		ParentRefs:   tcpRoute.Spec.ParentRefs,
	}
	if len(tcpRoute.Spec.Rules) == 0 {
		return routeir
	}
	for _, b := range tcpRoute.Spec.Rules[0].BackendRefs {
		routeir.Backends = append(routeir.Backends, ir.BackendRefIR{
			ClusterName:   string(b.Name),
			BackendObject: &ir.BackendObjectIR{},
			Weight:        uint32(ptr.Deref(b.Weight, 1)), //nolint:gosec // G115: Gateway API backend weight is int32, always non-negative, safe to convert to uint32
		})
	}

	return routeir
}

func tlsToIr(tlsRoute *gwv1a2.TLSRoute) *ir.TlsRouteIR {
	routeir := &ir.TlsRouteIR{
		ObjectSource: ir.ObjectSource{
			Namespace: tlsRoute.Namespace,
			Name:      tlsRoute.Name,
			Kind:      "TLSRoute",
			Group:     gwv1.GroupVersion.Group,
		},
		SourceObject: tlsRoute,
		ParentRefs:   tlsRoute.Spec.ParentRefs,
	}
	for _, h := range tlsRoute.Spec.Hostnames {
		routeir.Hostnames = append(routeir.Hostnames, string(h))
	}
	if len(tlsRoute.Spec.Rules) == 0 {
		return routeir
	}
	for _, b := range tlsRoute.Spec.Rules[0].BackendRefs {
		routeir.Backends = append(routeir.Backends, ir.BackendRefIR{
			ClusterName:   string(b.Name),
			BackendObject: &ir.BackendObjectIR{},
			Weight:        uint32(ptr.Deref(b.Weight, 1)), //nolint:gosec // G115: Gateway API backend weight is int32, always non-negative, safe to convert to uint32
		})
	}
	return routeir
}

func TestTCPListener(t *testing.T) {
	t.Run("multiple backend references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with multiple backend references
		tcpRoute := tcpRoute("test-tcp-route")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
							Weight: new(int32(50)),
						},
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc2",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8082)),
							},
							Weight: new(int32(50)),
						},
					},
				},
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that the TCP listener is properly created with multiple backend references
		g.Expect(f.ml.Listeners).To(HaveLen(1))
		g.Expect(f.ml.Listeners[0].TcpFilterChains).To(HaveLen(1))

		// Translate the listener to get the actual kgateway listener
		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener.BackendRefs).To(HaveLen(2))
	})

	t.Run("empty backend references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with an empty backend references
		tcpRoute := tcpRoute("test-empty-backend")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{BackendRefs: []gwv1.BackendRef{}}, // Empty BackendRefs
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that a TCP listener is created with no TCPHosts
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(BeEmpty(), "Expected no TCP listeners due to empty backend references")
	})

	t.Run("unsupported protocol", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a Listener with an unsupported protocol
		badListener := gwv1.Listener{
			Name:     "foo-unsupported",
			Protocol: gwv1.ProtocolType("UNSUPPORTED"),
			Port:     8080,
		}

		// Appending the TCP listener generates an error
		err := f.ml.AppendListener(lisToIr(badListener), nil, f.listenerReporter)
		g.Expect(err).To(MatchError(ContainSubstring("unsupported protocol")))

		// Validating that TCP listeners is empty due to the unsupported protocol
		g.Expect(f.ml.Listeners).To(BeEmpty(), "Expected no listeners due to unsupported protocol")
	})

	t.Run("invalid parent references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with a backend reference
		validRoute := tcpRoute("valid-tcp-route")
		validRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
						},
					},
				},
			},
		}

		// Creating an invalid TCPRoute with no parent references
		invalidRoute := tcpRoute("invalid-tcp-route")
		invalidRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{}, // No parent reference provided
			},
		}

		// Creating the RouteInfo with valid and invalid TCPRoutes
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(validRoute),
			},
			{
				Object: tcpToIr(invalidRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that one single destination TCP listener is created
		g.Expect(f.ml.Listeners).To(HaveLen(1)) // One valid listener

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener).NotTo(BeNil())
		g.Expect(tcpListener.BackendRefs[0]).NotTo(BeNil())
		g.Expect(tcpListener.BackendRefs[0].ClusterName).To(Equal("backend-svc1"))
	})

	t.Run("single weighted backend reference", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a weighted TCPRoute with a single backend reference
		tcpRoute := tcpRoute("test-tcp-route")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
							Weight: new(int32(100)),
						},
					},
				},
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that one TCP listener is created with a single destination
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener).NotTo(BeNil())

		// Access the destination field properly
		g.Expect(tcpListener.BackendRefs).To(HaveLen(1))
		singleDestination := tcpListener.BackendRefs[0]
		g.Expect(singleDestination).NotTo(BeNil(), "Expected a single-destination")
		g.Expect(tcpListener.BackendRefs[0].ClusterName).To(Equal("backend-svc1"))
	})

	t.Run("multiple weighted backend references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with multiple weighted backend references
		tcpRoute := tcpRoute("test-multi-weighted-tcp-route")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
							Weight: new(int32(60)),
						},
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc2",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8082)),
							},
							Weight: new(int32(40)),
						},
					},
				},
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that one TCP listener is created with multiple weighted destinations
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener).NotTo(BeNil())

		// Access the multi-destination field
		multiDestination := tcpListener.BackendRefs
		g.Expect(multiDestination).NotTo(BeNil(), "Expected a multi-destination for weighted backends")

		// Validate that there are two destinations with the correct weights
		g.Expect(multiDestination).To(HaveLen(2))

		dest1 := multiDestination[0]
		dest2 := multiDestination[1]

		// Ensure backend names, ports, and weights match expectations
		g.Expect(dest1.ClusterName).To(Equal("backend-svc1"))
		g.Expect(dest1.Weight).To(Equal(uint32(60)))

		g.Expect(dest2.ClusterName).To(Equal("backend-svc2"))
		g.Expect(dest2.Weight).To(Equal(uint32(40)))
	})

	t.Run("cross-namespace backendRef without ReferenceGrant", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with a backendRef to a different namespace
		tcpRoute := tcpRoute("cross-namespace-tcp-route")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc",
								Namespace: new(gwv1.Namespace("other-namespace")),
								Port:      new(gwv1.PortNumber(8080)),
							},
						},
					},
				},
			},
		}

		// Setting up the mock to return an error when ReferenceGrant is missing
		tcpIr := tcpToIr(tcpRoute)
		// simulate missing reference grant
		tcpIr.Backends[0].BackendObject = nil
		tcpIr.Backends[0].Err = errors.New("missing reference grant")

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpIr,
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that a TCP listener is created with no TCPHosts
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener).NotTo(BeNil())
		g.Expect(tcpListener.BackendRefs).To(HaveLen(1))

		tcpHost := tcpListener.BackendRefs[0]
		g.Expect(tcpHost.BackendObject).To(BeNil())
	})

	t.Run("listener condition for empty backend references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating a TCPRoute with an empty backend references
		tcpRoute := tcpRoute("test-empty-backend")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{BackendRefs: []gwv1.BackendRef{}}, // Empty BackendRefs
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		// Appending the TCP listener
		f.ml.AppendTcpListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that a TCP listener is created with no TCPHosts
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(BeEmpty(), "Expected no TCP listeners due to empty backend references")

		// Validating that the listener condition was set
		// Get the report map to check the status
		rm := reports.NewReportMap()
		testStatusReporter := reports.NewReporter(&rm)
		testGatewayReporter := testStatusReporter.Gateway(f.gateway)
		testListenerReporter := testGatewayReporter.Listener(&f.gwListener)

		// Re-create the MergedListeners with the test reporter to capture status
		testMl := &listener.MergedListeners{
			Listeners: []*listener.MergedListener{},
			Queries:   f.queries,
		}
		testMl.AppendTcpListener(lisToIr(f.gwListener), routes, testListenerReporter)
		testMl.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, testStatusReporter)

		// Check that the listener has the expected condition
		gatewayReport := rm.Gateway(f.gateway)
		g.Expect(gatewayReport).NotTo(BeNil())
		gotListenerReporter := gatewayReport.ListenerName(string(f.gwListener.Name))
		g.Expect(gotListenerReporter).NotTo(BeNil())

		// Cast to the concrete type to access the Status field
		listenerReport, ok := gotListenerReporter.(*reports.ListenerReport)
		g.Expect(ok).To(BeTrue(), "Expected ListenerReport type")

		// Find the Programmed condition
		var programmedCondition *metav1.Condition
		for i, condition := range listenerReport.Status.Conditions {
			if condition.Type == string(gwv1.ListenerConditionProgrammed) {
				programmedCondition = &listenerReport.Status.Conditions[i]
				break
			}
		}

		g.Expect(programmedCondition).NotTo(BeNil(), "Expected Programmed condition to be set")
		g.Expect(programmedCondition.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(programmedCondition.Reason).To(Equal(string(gwv1.ListenerReasonInvalid)))
		g.Expect(programmedCondition.Message).To(ContainSubstring("TCP/TLS listener has no valid backends or routes"))
	})

	t.Run("oldest TCPRoute wins conflict", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tcpTestListener())
		// Creating two TCPRoutes with different CreationTimestamps, both attached to the same listener
		parentRefs := []gwv1.ParentReference{
			{
				Name:      gwv1.ObjectName("test-gateway"),
				Namespace: new(gwv1.Namespace("default")),
				Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
			},
		}
		backendRefs := []gwv1.BackendRef{
			{
				BackendObjectReference: gwv1.BackendObjectReference{
					Name:      "backend-svc",
					Namespace: new(gwv1.Namespace("default")),
					Port:      new(gwv1.PortNumber(8080)),
				},
			},
		}

		olderRoute := tcpRoute("older-tcp-route")
		olderRoute.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		olderRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}

		newerRoute := tcpRoute("newer-tcp-route")
		newerRoute.CreationTimestamp = metav1.Now()
		newerRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}

		// Creating the RouteInfo slice with both routes
		// newer first, to prove ordering is by timestamp not slice order.
		// ParentRef mirrors the specific listener attachment as set by the query layer.
		routes := []*query.RouteInfo{
			{Object: tcpToIr(newerRoute), ParentRef: parentRefs[0]},
			{Object: tcpToIr(olderRoute), ParentRef: parentRefs[0]},
		}

		// Setting up a fresh reporter and translating the listener
		rm := reports.NewReportMap()
		testStatusReporter := reports.NewReporter(&rm)
		testListenerReporter := testStatusReporter.Gateway(f.gateway).Listener(&f.gwListener)

		testMl := &listener.MergedListeners{
			Listeners: []*listener.MergedListener{},
			Queries:   f.queries,
		}
		testMl.AppendTcpListener(lisToIr(f.gwListener), routes, testListenerReporter)
		translatedListener := testMl.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, testStatusReporter)

		// Validating that the oldest TCPRoute wins the filter chain
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainName).To(ContainSubstring(olderRoute.Name))
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainName).NotTo(ContainSubstring(newerRoute.Name))

		// Validating that the older TCPRoute is Accepted
		olderStatus := rm.BuildRouteStatus(f.ctx, olderRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(olderStatus).NotTo(BeNil())
		g.Expect(olderStatus.Parents).To(HaveLen(1))
		olderProgrammed := findProgrammedCondition(olderStatus.Parents[0].Conditions)
		g.Expect(olderProgrammed).NotTo(BeNil(), "Expected Programmed condition on older route")
		g.Expect(olderProgrammed.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(olderProgrammed.Reason).To(Equal(conditions.KgatewayReasonProgrammed))

		// Validating that the newer conflicting TCPRoute is rejected
		newerStatus := rm.BuildRouteStatus(f.ctx, newerRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(newerStatus).NotTo(BeNil())
		g.Expect(newerStatus.Parents).To(HaveLen(1))
		newerProgrammed := findProgrammedCondition(newerStatus.Parents[0].Conditions)
		g.Expect(newerProgrammed).NotTo(BeNil(), "Expected Programmed condition on newer route")
		g.Expect(newerProgrammed.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(newerProgrammed.Reason).To(Equal("Conflicted"))
	})
}

func TestTLSListener(t *testing.T) {
	t.Run("multiple backend references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tlsTestListener())
		tlsRoute := tlsRoute("test-tls-route")
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Hostnames: []gwv1a2.Hostname{"example.com"},
			Rules: []gwv1a2.TLSRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
							Weight: new(int32(50)),
						},
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc2",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8082)),
							},
							Weight: new(int32(50)),
						},
					},
				},
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tlsToIr(tlsRoute),
			},
		}

		// Appending the TLS listener
		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that the TLS listener is properly created with multiple backend references
		g.Expect(f.ml.Listeners).To(HaveLen(1))
		g.Expect(f.ml.Listeners[0].TcpFilterChains).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tlsListener := translatedListener.TcpFilterChain[0]
		g.Expect(tlsListener.BackendRefs).To(HaveLen(2))
		g.Expect(tlsListener.FilterChainCommon.Matcher.SniDomains).To(ContainElement("example.com"))
	})

	t.Run("invalid parent references", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tlsTestListener())
		// Creating a TLSRoute with a backend reference
		validRoute := tlsRoute("valid-tls-route")
		validRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TLSRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
						},
					},
				},
			},
		}

		// Creating an invalid TLSRoute with no parent references
		invalidRoute := tlsRoute("invalid-tls-route")
		invalidRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{}, // No parent reference provided
			},
		}

		// Creating the RouteInfo with valid and invalid TCPRoutes
		routes := []*query.RouteInfo{
			{
				Object: tlsToIr(validRoute),
			},
			{
				Object: tlsToIr(invalidRoute),
			},
		}

		// Appending the TLS listener
		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that one single destination TLS listener is created
		g.Expect(f.ml.Listeners).To(HaveLen(1)) // One valid listener

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tlsListener := translatedListener.TcpFilterChain[0]
		g.Expect(tlsListener).NotTo(BeNil())
		g.Expect(tlsListener.BackendRefs[0]).NotTo(BeNil())
		g.Expect(tlsListener.BackendRefs[0].ClusterName).To(Equal("backend-svc1"))
		g.Expect(tlsListener.FilterChainCommon.Matcher.SniDomains).To(ContainElement("example.com"))
	})

	t.Run("single weighted backend reference", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tlsTestListener())
		// Creating a weighted TLSRoute with a single backend reference
		tlsRoute := tlsRoute("test-tls-route")
		tlsRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TLSRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(8081)),
							},
							Weight: new(int32(100)),
						},
					},
				},
			},
		}

		// Creating the RouteInfo
		routes := []*query.RouteInfo{
			{
				Object: tlsToIr(tlsRoute),
			},
		}

		// Appending the TLS listener
		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		// Validating that one TLS listener is created with a single destination
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))

		tlsListener := translatedListener.TcpFilterChain[0]
		g.Expect(tlsListener).NotTo(BeNil())

		// Access the destination field properly
		g.Expect(tlsListener.BackendRefs).To(HaveLen(1))
		singleDestination := tlsListener.BackendRefs[0]
		g.Expect(singleDestination).NotTo(BeNil(), "Expected a single-destination")
		g.Expect(tlsListener.BackendRefs[0].ClusterName).To(Equal("backend-svc1"))
		g.Expect(tlsListener.FilterChainCommon.Matcher.SniDomains).To(ContainElement("example.com"))
	})

	t.Run("filter chain per intersecting hostname", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, tlsTestListener())
		f.gwListener.Hostname = new(gwv1.Hostname("*.example.com"))

		exactRoute := tlsRoute("exact-tls-route")
		exactRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{
					Name:      gwv1.ObjectName("test-gateway"),
					Namespace: new(gwv1.Namespace("default")),
					Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
				}},
			},
			Hostnames: []gwv1a2.Hostname{"abc.example.com"},
			Rules: []gwv1a2.TLSRouteRule{{
				BackendRefs: []gwv1.BackendRef{{
					BackendObjectReference: gwv1.BackendObjectReference{
						Name:      "backend-svc1",
						Namespace: new(gwv1.Namespace("default")),
						Port:      new(gwv1.PortNumber(8081)),
					},
				}},
			}},
		}

		wildcardRoute := tlsRoute("wildcard-tls-route")
		wildcardRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{
					Name:      gwv1.ObjectName("test-gateway"),
					Namespace: new(gwv1.Namespace("default")),
					Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
				}},
			},
			Hostnames: []gwv1a2.Hostname{"*.com"},
			Rules: []gwv1a2.TLSRouteRule{{
				BackendRefs: []gwv1.BackendRef{{
					BackendObjectReference: gwv1.BackendObjectReference{
						Name:      "backend-svc2",
						Namespace: new(gwv1.Namespace("default")),
						Port:      new(gwv1.PortNumber(8082)),
					},
				}},
			}},
		}

		routes := []*query.RouteInfo{
			{
				Object:            tlsToIr(exactRoute),
				HostnameOverrides: []string{"abc.example.com"},
			},
			{
				Object:            tlsToIr(wildcardRoute),
				HostnameOverrides: []string{"*.example.com"},
			},
		}

		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		g.Expect(f.ml.Listeners).To(HaveLen(1))
		g.Expect(f.ml.Listeners[0].TcpFilterChains).To(HaveLen(2))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, nil, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(2))

		backendsBySNI := map[string]string{}
		for _, fc := range translatedListener.TcpFilterChain {
			g.Expect(fc.FilterChainCommon.Matcher.SniDomains).To(HaveLen(1))
			g.Expect(fc.BackendRefs).To(HaveLen(1))
			backendsBySNI[fc.FilterChainCommon.Matcher.SniDomains[0]] = fc.BackendRefs[0].ClusterName
		}

		g.Expect(backendsBySNI).To(HaveKeyWithValue("abc.example.com", "backend-svc1"))
		g.Expect(backendsBySNI).To(HaveKeyWithValue("*.example.com", "backend-svc2"))
	})
}

func TestTerminatedTLSListenerWithTCPRoute(t *testing.T) {
	t.Run("no ALPN by default", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, terminatedTLSTestListener())
		tcpRoute := tcpRoute("tls-terminated-tcproute")
		tcpRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{
					{
						Name:      gwv1.ObjectName("test-gateway"),
						Namespace: new(gwv1.Namespace("default")),
						Kind:      new(gwv1.Kind(wellknown.GatewayKind)),
					},
				},
			},
			Rules: []gwv1a2.TCPRouteRule{
				{
					BackendRefs: []gwv1.BackendRef{
						{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      "backend-svc1",
								Namespace: new(gwv1.Namespace("default")),
								Port:      new(gwv1.PortNumber(3001)),
							},
						},
					},
				},
			},
		}

		expectTLSSecret(t, f.queries)

		routes := []*query.RouteInfo{
			{
				Object: tcpToIr(tcpRoute),
			},
		}

		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.listenerReporter)

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)
		g.Expect(translatedListener).NotTo(BeNil())
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))
		tcpListener := translatedListener.TcpFilterChain[0]
		g.Expect(tcpListener.FilterChainCommon.TLS).NotTo(BeNil())
		g.Expect(tcpListener.FilterChainCommon.TLS.AlpnProtocols).To(Equal([]string{string(annotations.AllowEmptyAlpnProtocols)}))
		g.Expect(tcpListener.FilterChainCommon.Matcher.SniDomains).To(Equal([]string{"example.com"}))
	})

	t.Run("match only the attached listener hostname", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, terminatedTLSTestListener())
		expectTLSSecret(t, f.queries).AnyTimes()
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()
		// Creating a second TLS listener on the same port with another hostname
		otherListener := *f.gwListener.DeepCopy()
		otherListener.Name = "bar-tls-tcproute"
		otherListener.Hostname = new(gwv1.Hostname("other.example.com"))

		route := tcpRoute("tcp-route")
		route.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}
		otherRoute := tcpRoute("other-tcp-route")
		otherRoute.Spec = *route.Spec.DeepCopy()

		f.ml.AppendTlsListener(lisToIr(f.gwListener), []*query.RouteInfo{{Object: tcpToIr(route)}}, f.listenerReporter)
		f.ml.AppendTlsListener(lisToIr(otherListener), []*query.RouteInfo{{Object: tcpToIr(otherRoute)}}, f.statusReporter.Gateway(f.gateway).Listener(&otherListener))
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		// Validating that each TCPRoute's filter chain matches its own listener's hostname
		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)
		haveChain := func(name, sni string) types.GomegaMatcher {
			return SatisfyAll(
				WithTransform(func(c ir.TcpIR) string { return c.FilterChainName }, ContainSubstring(name)),
				WithTransform(func(c ir.TcpIR) []string { return c.Matcher.SniDomains }, Equal([]string{sni})),
			)
		}
		g.Expect(translatedListener.TcpFilterChain).To(ConsistOf(
			haveChain("default.tcp-route", "example.com"),
			haveChain("default.other-tcp-route", "other.example.com"),
		))
	})

	t.Run("oldest route wins same SNI conflict", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, terminatedTLSTestListener())
		expectTLSSecret(t, f.queries).AnyTimes()
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()
		// Creating routes that all resolve to the listener's hostname, with different CreationTimestamps
		olderRoute := tcpRoute("older-tcp-route")
		olderRoute.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		olderRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}

		newerRoute := tcpRoute("newer-tcp-route")
		newerRoute.CreationTimestamp = metav1.Now()
		newerRoute.Spec = *olderRoute.Spec.DeepCopy()

		newerTLSRoute := tlsRoute("newer-tls-route")
		newerTLSRoute.CreationTimestamp = metav1.Now()
		newerTLSRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TLSRouteRule{{BackendRefs: backendRefs}},
		}

		// newer first, to prove ordering is by timestamp not slice order.
		routes := []*query.RouteInfo{
			{Object: tlsToIr(newerTLSRoute), ParentRef: parentRefs[0], HostnameOverrides: []string{"example.com"}},
			{Object: tcpToIr(newerRoute), ParentRef: parentRefs[0]},
			{Object: tcpToIr(olderRoute), ParentRef: parentRefs[0]},
		}

		rm := reports.NewReportMap()
		f.statusReporter = reports.NewReporter(&rm)
		f.ml.AppendTlsListener(lisToIr(f.gwListener), routes, f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener))
		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)

		// Validating that the routes share one filter chain, which the oldest route wins
		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1))
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainName).To(ContainSubstring(olderRoute.Name))
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainCommon.Matcher.SniDomains).To(Equal([]string{"example.com"}))

		// Validating that the older TCPRoute is Programmed and the newer routes are rejected
		olderStatus := rm.BuildRouteStatus(f.ctx, olderRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(olderStatus).NotTo(BeNil())
		g.Expect(olderStatus.Parents).To(HaveLen(1))
		olderProgrammed := findProgrammedCondition(olderStatus.Parents[0].Conditions)
		g.Expect(olderProgrammed).NotTo(BeNil(), "Expected Programmed condition on older route")
		g.Expect(olderProgrammed.Status).To(Equal(metav1.ConditionTrue))

		newerStatus := rm.BuildRouteStatus(f.ctx, newerRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(newerStatus).NotTo(BeNil())
		g.Expect(newerStatus.Parents).To(HaveLen(1))
		newerProgrammed := findProgrammedCondition(newerStatus.Parents[0].Conditions)
		g.Expect(newerProgrammed).NotTo(BeNil(), "Expected Programmed condition on newer TCPRoute")
		g.Expect(newerProgrammed.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(newerProgrammed.Reason).To(Equal("Conflicted"))

		newerTLSStatus := rm.BuildRouteStatus(f.ctx, newerTLSRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(newerTLSStatus).NotTo(BeNil())
		g.Expect(newerTLSStatus.Parents).To(HaveLen(1))
		newerTLSProgrammed := findProgrammedCondition(newerTLSStatus.Parents[0].Conditions)
		g.Expect(newerTLSProgrammed).NotTo(BeNil(), "Expected Programmed condition on newer TLSRoute")
		g.Expect(newerTLSProgrammed.Status).To(Equal(metav1.ConditionFalse))
		g.Expect(newerTLSProgrammed.Reason).To(Equal("Conflicted"))
	})

	t.Run("oldest of two TCPRoutes on a listener with a hostname wins", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, terminatedTLSTestListener())
		expectTLSSecret(t, f.queries).AnyTimes()
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()
		olderRoute := tcpRoute("older-tcp-route")
		olderRoute.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		olderRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}
		newerRoute := tcpRoute("newer-tcp-route")
		newerRoute.CreationTimestamp = metav1.Now()
		newerRoute.Spec = *olderRoute.Spec.DeepCopy()

		rm := reports.NewReportMap()
		f.statusReporter = reports.NewReporter(&rm)
		f.ml.AppendTlsListener(lisToIr(f.gwListener), []*query.RouteInfo{
			{Object: tcpToIr(newerRoute), ParentRef: parentRefs[0]},
			{Object: tcpToIr(olderRoute), ParentRef: parentRefs[0]},
		}, f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener))
		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)

		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1), "identical matchers would make Envoy reject the listener")
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainName).To(ContainSubstring(olderRoute.Name))
		g.Expect(translatedListener.TcpFilterChain[0].Matcher.SniDomains).To(Equal([]string{"example.com"}))

		newerStatus := rm.BuildRouteStatus(f.ctx, newerRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(newerStatus).NotTo(BeNil())
		g.Expect(newerStatus.Parents).To(HaveLen(1))
		g.Expect(newerStatus.Parents[0].Conditions).To(ContainElement(SatisfyAll(
			HaveField("Type", conditions.KgatewayConditionProgrammed),
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "Conflicted"),
		)))
	})

	t.Run("older TLSRoute without hostnames wins over a TCPRoute", func(t *testing.T) {
		g := NewWithT(t)
		f := newListenerFixture(t, terminatedTLSTestListener())
		expectTLSSecret(t, f.queries).AnyTimes()
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()
		olderTLSRoute := tlsRoute("older-tls-route")
		olderTLSRoute.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		olderTLSRoute.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TLSRouteRule{{BackendRefs: backendRefs}},
		}
		newerRoute := tcpRoute("newer-tcp-route")
		newerRoute.CreationTimestamp = metav1.Now()
		newerRoute.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}

		rm := reports.NewReportMap()
		f.statusReporter = reports.NewReporter(&rm)
		f.ml.AppendTlsListener(lisToIr(f.gwListener), []*query.RouteInfo{
			{Object: tcpToIr(newerRoute), ParentRef: parentRefs[0]},
			{Object: tlsToIr(olderTLSRoute), ParentRef: parentRefs[0]},
		}, f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener))
		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)

		g.Expect(translatedListener.TcpFilterChain).To(HaveLen(1), "identical matchers would make Envoy reject the listener")
		g.Expect(translatedListener.TcpFilterChain[0].FilterChainName).To(ContainSubstring(olderTLSRoute.Name))
		g.Expect(translatedListener.TcpFilterChain[0].Matcher.SniDomains).To(Equal([]string{"example.com"}))

		newerStatus := rm.BuildRouteStatus(f.ctx, newerRoute, wellknown.DefaultGatewayControllerName)
		g.Expect(newerStatus).NotTo(BeNil())
		g.Expect(newerStatus.Parents).To(HaveLen(1))
		g.Expect(newerStatus.Parents[0].Conditions).To(ContainElement(SatisfyAll(
			HaveField("Type", conditions.KgatewayConditionProgrammed),
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "Conflicted"),
		)))
	})
}

// TestTerminatedTLSListenersSharingSNIDomains covers two TLS listeners of a port whose filter chains
// claim the same SNI domain: foo-tls-tcproute for a.example.com and wildcard-tls for *.example.com.
func TestTerminatedTLSListenersSharingSNIDomains(t *testing.T) {
	// newFixture returns the fixture of the a.example.com listener, the wildcard listener, and the
	// report map both listeners report to.
	newFixture := func(t *testing.T) (*listenerFixture, gwv1.Listener, *reports.ReportMap) {
		t.Helper()
		gwListener := terminatedTLSTestListener()
		gwListener.Hostname = new(gwv1.Hostname("a.example.com"))
		f := newListenerFixture(t, gwListener)
		expectTLSSecret(t, f.queries).AnyTimes()

		wildcardListener := *f.gwListener.DeepCopy()
		wildcardListener.Name = "wildcard-tls"
		wildcardListener.Hostname = new(gwv1.Hostname("*.example.com"))

		rm := reports.NewReportMap()
		f.statusReporter = reports.NewReporter(&rm)
		return f, wildcardListener, &rm
	}
	haveChain := func(name string, sni ...string) types.GomegaMatcher {
		return SatisfyAll(
			WithTransform(func(c ir.TcpIR) string { return c.FilterChainName }, ContainSubstring(name)),
			WithTransform(func(c ir.TcpIR) []string { return c.Matcher.SniDomains }, Equal(sni)),
		)
	}
	haveConflicted := func(message string) types.GomegaMatcher {
		return ContainElement(SatisfyAll(
			HaveField("Type", conditions.KgatewayConditionProgrammed),
			HaveField("Status", metav1.ConditionFalse),
			HaveField("Reason", "Conflicted"),
			HaveField("Message", ContainSubstring(message)),
		))
	}

	t.Run("shared SNI domain goes to the more specific listener", func(t *testing.T) {
		g := NewWithT(t)
		f, wildcardListener, rm := newFixture(t)
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()

		tcp := tcpRoute("tcp-route")
		tcp.Spec = gwv1a2.TCPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TCPRouteRule{{BackendRefs: backendRefs}},
		}
		tls := tlsRoute("tls-route")
		tls.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TLSRouteRule{{BackendRefs: backendRefs}},
		}

		// The wildcard listener first, to prove ordering is by listener hostname, not slice order.
		f.ml.AppendTlsListener(lisToIr(wildcardListener), []*query.RouteInfo{
			{Object: tlsToIr(tls), ParentRef: parentRefs[0], HostnameOverrides: []string{"a.example.com", "b.example.com"}},
		}, f.statusReporter.Gateway(f.gateway).Listener(&wildcardListener))
		f.ml.AppendTlsListener(lisToIr(f.gwListener), []*query.RouteInfo{
			{Object: tcpToIr(tcp), ParentRef: parentRefs[0]},
		}, f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener))
		g.Expect(f.ml.Listeners).To(HaveLen(1))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)
		g.Expect(translatedListener.TcpFilterChain).To(ConsistOf(
			haveChain("default.tcp-route", "a.example.com"),
			haveChain("default.tls-route", "b.example.com"),
		), "filter chains sharing an SNI domain would make Envoy reject the listener")

		tlsStatus := rm.BuildRouteStatus(f.ctx, tls, wellknown.DefaultGatewayControllerName)
		g.Expect(tlsStatus).NotTo(BeNil())
		g.Expect(tlsStatus.Parents).To(HaveLen(1))
		g.Expect(tlsStatus.Parents[0].Conditions).To(haveConflicted(
			"Programmed for SNI domains [b.example.com]; not programmed for SNI domains owned by other routes: a.example.com (owned by listener foo-tls-tcproute)"))

		tcpStatus := rm.BuildRouteStatus(f.ctx, tcp, wellknown.DefaultGatewayControllerName)
		g.Expect(tcpStatus).NotTo(BeNil())
		g.Expect(tcpStatus.Parents).To(HaveLen(1))
		g.Expect(tcpStatus.Parents[0].Conditions).NotTo(haveConflicted(""), "the TCPRoute owns all its SNI domains")
	})

	t.Run("route that loses all its SNI domains is dropped even if it is older", func(t *testing.T) {
		g := NewWithT(t)
		f, wildcardListener, rm := newFixture(t)
		parentRefs := testGatewayParentRefs()
		backendRefs := terminatedTLSBackendRefs()

		older := tlsRoute("older-tls-route")
		older.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		older.Spec = gwv1a2.TLSRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parentRefs},
			Rules:           []gwv1a2.TLSRouteRule{{BackendRefs: backendRefs}},
		}
		newer := tlsRoute("newer-tls-route")
		newer.CreationTimestamp = metav1.Now()
		newer.Spec = *older.Spec.DeepCopy()

		f.ml.AppendTlsListener(lisToIr(wildcardListener), []*query.RouteInfo{
			{Object: tlsToIr(older), ParentRef: parentRefs[0], HostnameOverrides: []string{"a.example.com"}},
		}, f.statusReporter.Gateway(f.gateway).Listener(&wildcardListener))
		f.ml.AppendTlsListener(lisToIr(f.gwListener), []*query.RouteInfo{
			{Object: tlsToIr(newer), ParentRef: parentRefs[0], HostnameOverrides: []string{"a.example.com"}},
		}, f.statusReporter.Gateway(f.gateway).Listener(&f.gwListener))

		translatedListener := f.ml.Listeners[0].TranslateListener(krt.TestingDummyContext{}, f.ctx, f.queries, f.statusReporter)
		g.Expect(translatedListener.TcpFilterChain).To(ConsistOf(
			haveChain("default.newer-tls-route", "a.example.com"),
		))

		olderStatus := rm.BuildRouteStatus(f.ctx, older, wellknown.DefaultGatewayControllerName)
		g.Expect(olderStatus).NotTo(BeNil())
		g.Expect(olderStatus.Parents).To(HaveLen(1))
		g.Expect(olderStatus.Parents[0].Conditions).To(haveConflicted(
			"Not programmed, all SNI domains are owned by other routes: a.example.com (owned by listener foo-tls-tcproute)"))
	})
}

func tcpRoute(name string) *gwv1a2.TCPRoute {
	return &gwv1a2.TCPRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.TCPRouteKind,
			APIVersion: gwv1a2.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
	}
}

func tlsRoute(name string) *gwv1a2.TLSRoute {
	return &gwv1a2.TLSRoute{
		TypeMeta: metav1.TypeMeta{
			Kind:       wellknown.TLSRouteKind,
			APIVersion: gwv1a2.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
	}
}
