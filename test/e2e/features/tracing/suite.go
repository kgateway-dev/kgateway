//go:build e2e

package tracing

import (
	"context"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/onsi/gomega"
	"github.com/stretchr/testify/suite"
	"istio.io/istio/pkg/test/util/retry"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
	"github.com/kgateway-dev/kgateway/v2/test/e2e"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/common"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/tests/base"
	"github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

var _ e2e.NewSuiteFunc = NewTestingSuite

type testingSuite struct {
	*base.BaseTestingSuite
}

func NewTestingSuite(ctx context.Context, testInst *e2e.TestInstallation) suite.TestingSuite {
	return &testingSuite{
		base.NewBaseTestingSuite(ctx, testInst, setup, testCases),
	}
}

// gateway resolves the address of the Gateway under test.
func (s *testingSuite) gateway() *common.Gateway {
	gw := common.NewGateway(s.Ctx, s.T(), s.TestInstallation, types.NamespacedName{
		Name:      proxyObjectMeta.Name,
		Namespace: proxyObjectMeta.Namespace,
	})
	return &gw
}

func (s *testingSuite) TestOTelTracing() {
	s.testOTelTracing(otelCollectorPod)
}

func (s *testingSuite) TestOTelTracingSecure() {
	s.testOTelTracing(otelCollectorSecurePod)
}

// testOTelTracing makes a request to the httpbin service
// and checks if the collector pod logs contain the expected lines
func (s *testingSuite) testOTelTracing(collectorPod string) {
	s.TestInstallation.AssertionsT(s.T()).EventuallyListenerPolicyCondition(s.Ctx, "tracing-policy", "default", gwv1.GatewayConditionAccepted, metav1.ConditionTrue)

	// The headerValue passed is used to differentiate between multiple calls by identifying a unique trace per call
	gw := s.gateway()
	headerValue := strconv.Itoa(rand.Intn(10000)) //nolint:gosec // G404: Using math/rand for test trace identification is acceptable
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		// make curl request to httpbin service with the custom header
		gw.SendWithRetry(
			s.Ctx,
			s.T(),
			&matchers.HttpResponse{
				StatusCode: 200,
			},
			[]retry.Option{retry.Timeout(20 * time.Second)},
			curl.WithHostHeader("www.example.com"),
			curl.WithHeader("x-header-tag", headerValue),
			curl.WithPort(8080),
			curl.WithPath("/status/200"),
		)

		// Example trace found in the otel-collector logs
		// {"level":"info","ts":"2025-06-20T17:58:58.513Z","msg":"ResourceSpans #0\nResource SchemaURL: \nResource attributes:\n     -> service.name: Str(my:service)\n     -> telemetry.sdk.language: Str(cpp)\n     -> telemetry.sdk.name: Str(envoy)\n     -> telemetry.sdk.version: Str(a152096e910205ccf09863f93fc66150dc5438aa/1.34.1/Distribution/RELEASE/BoringSSL)\nScopeSpans #0\nScopeSpans SchemaURL: \nInstrumentationScope envoy a152096e910205ccf09863f93fc66150dc5438aa/1.34.1/Distribution/RELEASE/BoringSSL\nSpan #0\n    Trace ID       : 3771968e2d941a83f41517dd052fbfdb\n    Parent ID      : \n    ID             : 8d10646806636467\n    Name           : ingress\n    Kind           : Server\n    Start time     : 2025-06-20 17:58:55.73679 +0000 UTC\n    End time       : 2025-06-20 17:58:55.759439 +0000 UTC\n    Status code    : Unset\n    Status message : \nAttributes:\n     -> node_id: Str(gw-7fc7dbd6fc-fb24g.default)\n     -> zone: Str()\n     -> guid:x-request-id: Str(b5fa5226-ad2f-90a1-bd3a-e02d834301cd)\n     -> http.url: Str(http://www.example.com/status/200)\n     -> http.method: Str(GET)\n     -> downstream_cluster: Str(-)\n     -> user_agent: Str(curl/7.83.1-DEV)\n     -> http.protocol: Str(HTTP/1.1)\n     -> peer.address: Str(10.244.0.21)\n     -> request_size: Str(0)\n     -> response_size: Str(0)\n     -> component: Str(proxy)\n     -> upstream_cluster: Str(kube_httpbin_httpbin_8000)\n     -> upstream_cluster.name: Str(kube_httpbin_httpbin_8000)\n     -> http.status_code: Str(200)\n     -> response_flags: Str(-)\n     -> custom: Str(literal)\n     -> request: Str(value)\n","kind":"exporter","data_type":"traces","name":"debug"}
		expectedLines := []string{
			`-> http.url: Str(http://www.example.com/status/200)`,
			`-> http.method: Str(GET)`,
			`-> http.status_code: Str(200)`,
			`-> upstream_cluster: Str(kube_httpbin_httpbin_8000)`,
			// Span names rendered from the operation and upstreamOperation format strings in the ListenerPolicy
			`Name           : GET www.example.com`,
			`Name           : upstream www.example.com`,
			// User provided in the ListenerPolicy
			`-> service.name: Str(my:service)`,
			// Default resource attributes set via OTEL_RESOURCE_ATTRIBUTES env var in the Helm chart
			`-> k8s.namespace.name: Str(default)`,
			`-> k8s.container.name: Str(kgateway-proxy)`,
			`-> service.instance.id: Str(`,
			`-> k8s.pod.name: Str(`,
			`-> k8s.pod.uid: Str(`,
			`-> k8s.node.name: Str(`,
			`-> k8s.deployment.name: Str(`,
			// User-appended resource attributes from GatewayParameters
			`-> service.namespace: Str(test)`,
			`-> environment: Str(detector)`,
			`-> resource: Str(attribute)`,
			// Custom tag passed in the config
			`-> custom: Str(literal)`,
			// Custom tag fetched from the request header
			fmt.Sprintf("-> request: Str(%s)", headerValue),
		}

		// fetch the collector pod logs
		logs, err := s.TestInstallation.Actions.Kubectl().GetContainerLogs(s.Ctx, "default", collectorPod)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "Failed to get pod logs")

		// check if the logs match the patterns
		allMatched := true
		for _, line := range expectedLines {
			if !strings.Contains(logs, line) {
				allMatched = false
			}
		}
		g.Expect(allMatched).To(gomega.BeTrue(), "lines not found in logs")
	}, time.Second*60, time.Millisecond*500, "should find traces in collector pod logs").Should(gomega.Succeed())
}

// TestRouteTracingCustomAttributes verifies that a TrafficPolicy with route-level tracing
// adds custom tags to traces alongside listener-level tags from the ListenerPolicy.
func (s *testingSuite) TestRouteTracingCustomAttributes() {
	// Wait for listener-level tracing policy to be accepted
	s.TestInstallation.AssertionsT(s.T()).EventuallyListenerPolicyCondition(s.Ctx, "tracing-policy", "default", gwv1.GatewayConditionAccepted, metav1.ConditionTrue)

	gw := s.gateway()
	headerValue := strconv.Itoa(rand.Intn(10000)) //nolint:gosec // G404: Using math/rand for test trace identification is acceptable
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		gw.SendWithRetry(
			s.Ctx,
			s.T(),
			&matchers.HttpResponse{
				StatusCode: 200,
			},
			[]retry.Option{retry.Timeout(20 * time.Second)},
			curl.WithHostHeader("www.example.com"),
			curl.WithHeader("x-route-header", headerValue),
			curl.WithPort(8080),
			curl.WithPath("/status/200"),
		)

		expectedLines := []string{
			// Standard trace attributes
			`-> http.url: Str(http://www.example.com/status/200)`,
			`-> http.method: Str(GET)`,
			`-> http.status_code: Str(200)`,
			// Listener-level custom tags from ListenerPolicy should still be present
			`-> custom: Str(literal)`,
			// Route-level custom tags from TrafficPolicy
			`-> route-tag: Str(route-tag-value)`,
			// Route-level custom tag fetched from request header
			fmt.Sprintf("-> route-request-header: Str(%s)", headerValue),
		}

		logs, err := s.TestInstallation.Actions.Kubectl().GetContainerLogs(s.Ctx, "default", otelCollectorPod)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "Failed to get pod logs")

		allMatched := true
		for _, line := range expectedLines {
			if !strings.Contains(logs, line) {
				allMatched = false
			}
		}
		g.Expect(allMatched).To(gomega.BeTrue(), "expected trace attributes not found in collector logs")
	}, time.Second*60, time.Millisecond*500, "should find route-level trace tags in collector pod logs").Should(gomega.Succeed())
}

// TestRouteTracingDisable verifies that a TrafficPolicy with tracing disabled
// prevents traces from being emitted for the targeted route.
func (s *testingSuite) TestRouteTracingDisable() {
	// Wait for listener-level tracing policy and the route-level disable to be accepted
	s.TestInstallation.AssertionsT(s.T()).EventuallyListenerPolicyCondition(s.Ctx, "tracing-policy", "default", gwv1.GatewayConditionAccepted, metav1.ConditionTrue)
	s.TestInstallation.AssertionsT(s.T()).EventuallyTrafficPolicyCondition(s.Ctx, "route-tracing-disable-policy", "httpbin", gwv1.PolicyConditionAccepted, metav1.ConditionTrue)

	// Use a unique marker to identify requests from this test
	marker := fmt.Sprintf("disable-test-%v", rand.Intn(10000)) //nolint:gosec // G404: Using math/rand for test trace identification is acceptable

	// Make several requests with the unique marker header
	gw := s.gateway()
	for range 5 {
		gw.SendWithRetry(
			s.Ctx,
			s.T(),
			&matchers.HttpResponse{
				StatusCode: 200,
			},
			[]retry.Option{retry.Timeout(20 * time.Second)},
			curl.WithHostHeader("www.example.com"),
			curl.WithHeader("x-header-tag", marker),
			curl.WithPort(8080),
			curl.WithPath("/status/200"),
		)
	}

	// Verify that no traces with our unique marker reach the collector. Envoy flushes
	// spans every 5s, so watch the collector logs for a little longer than that.
	s.TestInstallation.AssertionsT(s.T()).Gomega.Consistently(func(g gomega.Gomega) {
		logs, err := s.TestInstallation.Actions.Kubectl().GetContainerLogs(s.Ctx, "default", otelCollectorPod)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "Failed to get pod logs")
		g.Expect(logs).NotTo(gomega.ContainSubstring(marker), "traces should not be emitted when route tracing is disabled")
	}, time.Second*6, time.Millisecond*500).Should(gomega.Succeed())
}
