//go:build e2e

package tracing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"regexp"
	"strconv"
	"time"

	"github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/common"
)

// TestDatadogTracing checks Envoy's Datadog tracer with the default propagation styles
// (Datadog and W3C tracecontext): a request carrying only Datadog headers is joined to
// the caller's trace, the upstream gets Datadog and W3C context for the gateway's span
// but no B3, and the spans reach the collector's Datadog intake.
func (s *testingSuite) TestDatadogTracing() {
	s.TestInstallation.AssertionsT(s.T()).EventuallyListenerPolicyCondition(s.Ctx, "tracing-policy-datadog", "default", gwv1.GatewayConditionAccepted, metav1.ConditionTrue)

	traceID := randomUint64()
	parentID := randomUint64()

	callerParent := strconv.FormatUint(parentID, 10)
	upstream := s.echoedHeaders(s.gateway(),
		// Without the tracer the caller's x-datadog-* headers pass through unchanged; the
		// tracer replaces the parent id with its own span's.
		func(h headers) error {
			if p := h.get("X-Datadog-Parent-Id"); p == "" || p == callerParent {
				return fmt.Errorf("x-datadog-parent-id %q was not rewritten by the tracer", p)
			}
			return nil
		},
		curl.WithHeader("x-datadog-trace-id", strconv.FormatUint(traceID, 10)),
		curl.WithHeader("x-datadog-parent-id", strconv.FormatUint(parentID, 10)),
		curl.WithHeader("x-datadog-sampling-priority", "1"),
	)

	// Joined: same trace, and the parent is now the gateway's span, not the caller's.
	s.Equal(strconv.FormatUint(traceID, 10), upstream.get("X-Datadog-Trace-Id"), "upstream should stay in the caller's Datadog trace")
	// tracecontext is a default style: the W3C header carries the same trace.
	s.Regexp(fmt.Sprintf(`^00-[0-9a-f]{16}%016x-[0-9a-f]{16}-01$`, traceID), upstream.get("Traceparent"), "upstream should get W3C context for the same trace")
	// B3 is not a default style.
	s.Empty(upstream.get("X-B3-Traceid"), "B3 should not be injected without DD_TRACE_PROPAGATION_STYLE_INJECT")

	s.eventuallyCollectorHasSpan(traceID, parentID, "dd-service")
}

// TestDatadogTracingB3 checks a Gateway whose proxy sets DD_TRACE_PROPAGATION_STYLE_EXTRACT
// and _INJECT to datadog,tracecontext,b3multi: a request carrying only B3 headers is joined
// to the caller's trace, and the upstream gets consistent B3, W3C and Datadog context.
func (s *testingSuite) TestDatadogTracingB3() {
	s.TestInstallation.AssertionsT(s.T()).EventuallyListenerPolicyCondition(s.Ctx, "tracing-policy-datadog-b3", "default", gwv1.GatewayConditionAccepted, metav1.ConditionTrue)

	traceHigh, traceLow := randomUint64(), randomUint64()
	b3TraceID := fmt.Sprintf("%016x%016x", traceHigh, traceLow)
	parentID := randomUint64()
	b3SpanID := fmt.Sprintf("%016x", parentID)

	gw := common.NewGateway(s.Ctx, s.T(), s.TestInstallation, types.NamespacedName{Name: "gw-dd-b3", Namespace: "default"})
	upstream := s.echoedHeaders(&gw,
		// The caller sends no Datadog headers, so only the tracer can add them.
		func(h headers) error {
			if h.get("X-Datadog-Trace-Id") == "" {
				return errors.New("no x-datadog-trace-id: the tracer has not handled the request")
			}
			return nil
		},
		curl.WithHeader("x-b3-traceid", b3TraceID),
		curl.WithHeader("x-b3-spanid", b3SpanID),
		curl.WithHeader("x-b3-sampled", "1"),
	)

	// Joined in B3: same trace id, the gateway's span as the new span id.
	s.Equal(b3TraceID, upstream.get("X-B3-Traceid"), "upstream should stay in the caller's B3 trace")
	gatewaySpanID := upstream.get("X-B3-Spanid")
	s.Regexp(`^[0-9a-f]{16}$`, gatewaySpanID, "upstream should get a B3 span id")
	s.NotEqual(b3SpanID, gatewaySpanID, "upstream B3 span should be the gateway's span")

	// The other two formats describe the same trace and span.
	s.Equal(fmt.Sprintf("00-%s-%s-01", b3TraceID, gatewaySpanID), upstream.get("Traceparent"), "W3C context should match the B3 context")
	s.Equal(strconv.FormatUint(traceLow, 10), upstream.get("X-Datadog-Trace-Id"), "Datadog trace id should be the low 64 bits of the B3 trace id")
	gatewaySpan, err := strconv.ParseUint(gatewaySpanID, 16, 64)
	s.Require().NoError(err)
	s.Equal(strconv.FormatUint(gatewaySpan, 10), upstream.get("X-Datadog-Parent-Id"), "Datadog parent id should be the gateway's span")
	s.Contains(upstream.get("X-Datadog-Tags"), fmt.Sprintf("_dd.p.tid=%016x", traceHigh), "Datadog tags should carry the high 64 bits of the trace id")

	s.eventuallyCollectorHasSpan(traceLow, parentID, "dd-b3-service")
}

// headers is go-httpbin's /headers response: every header the upstream received.
type headers struct {
	Headers map[string][]string `json:"headers"`
}

func (h headers) get(name string) string {
	if v := h.Headers[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// echoedHeaders sends requests through gw to httpbin's /headers until applied reports that
// the Datadog tracer has handled one, and returns the headers the upstream received for it.
// A 200 alone is not enough: the Gateway serves the route before the tracing config reaches
// Envoy, and the policy's Accepted condition does not mean it has.
func (s *testingSuite) echoedHeaders(gw *common.Gateway, applied func(headers) error, opts ...curl.Option) headers {
	opts = append([]curl.Option{
		curl.WithHostHeader("www.example.com"),
		curl.WithPort(8080),
		curl.WithPath("/headers"),
	}, opts...)

	var out headers
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		resp, err := gw.Do(s.Ctx, opts...)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		defer resp.Body.Close()
		g.Expect(resp.StatusCode).To(gomega.Equal(200))
		body, err := io.ReadAll(resp.Body)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		var h headers
		g.Expect(json.Unmarshal(body, &h)).To(gomega.Succeed(), "httpbin /headers body: %s", body)
		g.Expect(applied(h)).To(gomega.Succeed())
		out = h
	}, 60*time.Second, time.Second, "the Datadog tracer should handle the request").Should(gomega.Succeed())
	return out
}

// eventuallyCollectorHasSpan waits for the collector's debug exporter to log the gateway's
// server span: in the caller's trace (matched on the low 64 bits, which is all the Datadog
// intake carries in its trace id), with the caller's span as its parent.
func (s *testingSuite) eventuallyCollectorHasSpan(traceLow, parentID uint64, serviceName string) {
	traceLine := regexp.MustCompile(fmt.Sprintf(`Trace ID\s+: [0-9a-f]{16}%016x`, traceLow))
	parentLine := fmt.Sprintf("Parent ID      : %016x", parentID)
	serviceLine := fmt.Sprintf("-> service.name: Str(%s)", serviceName)

	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		logs, err := s.TestInstallation.Actions.Kubectl().GetContainerLogs(s.Ctx, "default", otelCollectorPod)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "Failed to get pod logs")
		g.Expect(traceLine.MatchString(logs)).To(gomega.BeTrue(), "no span for trace %016x in collector logs", traceLow)
		g.Expect(logs).To(gomega.ContainSubstring(parentLine), "no span with the caller's span as parent")
		g.Expect(logs).To(gomega.ContainSubstring(serviceLine), "no span with the configured service name")
	}, 60*time.Second, 5*time.Second, "should find the gateway's Datadog span in collector logs").Should(gomega.Succeed())
}

func randomUint64() uint64 {
	// Keep the top bit clear: some Datadog libraries treat ids as signed 64-bit.
	return rand.Uint64() >> 1 //nolint:gosec // G404: test trace ids need no crypto randomness
}
