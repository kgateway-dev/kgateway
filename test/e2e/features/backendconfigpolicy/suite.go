//go:build e2e

package backendconfigpolicy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"

	adminv3 "github.com/envoyproxy/go-control-plane/envoy/admin/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoy_upstreams_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"github.com/onsi/gomega"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"istio.io/istio/pkg/test/util/retry"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
	"github.com/kgateway-dev/kgateway/v2/test/e2e"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/common"
	testdefaults "github.com/kgateway-dev/kgateway/v2/test/e2e/defaults"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/tests/base"
	"github.com/kgateway-dev/kgateway/v2/test/envoyutils/admincli"
	testmatchers "github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
	"github.com/kgateway-dev/kgateway/v2/test/helpers"
)

var _ e2e.NewSuiteFunc = NewTestingSuite

// testingSuite defines the test suite for BackendConfigPolicy e2e tests
type testingSuite struct {
	*base.BaseTestingSuite
}

func NewTestingSuite(ctx context.Context, testInst *e2e.TestInstallation) suite.TestingSuite {
	// define which manifests are applied for each test
	testCases := map[string]*base.TestCase{
		"TestBackendConfigPolicy": {
			Manifests: []string{setupManifest},
		},
		"TestBackendConfigPolicyDNS": {
			Manifests: []string{nginxManifest, dnsManifest},
		},
		"TestBackendConfigPolicyTLSInsecureSkipVerify": {
			Manifests: []string{tlsInsecureManifest, nginxManifest},
		},
		"TestBackendConfigPolicySimpleTLS": {
			Manifests: []string{simpleTLSManifest, nginxManifest},
		},
		"TestBackendConfigPolicyTLSSystemCA": {
			Manifests: []string{nginxManifest, systemCAManifest},
		},
		"TestBackendConfigPolicyTLSSystemCASNI": {
			// Both manifests share the system-ca-gw Gateway and the nginx Pod, so they
			// are applied and torn down together.
			Manifests: []string{systemCASNIManifest, systemCAAutoSNIManifest},
		},
		"TestBackendConfigPolicyOutlierDetection": {
			Manifests: []string{setupManifest, outlierDetectionManifest},
		},
		"TestBackendConfigPolicyClearStaleStatus": {
			Manifests: []string{setupManifest},
		},
		"TestBackendConfigPolicyUpstreamProxyProtocol": {
			Manifests: []string{upstreamProxyProtocolManifest},
		},
		"TestBackendConfigPolicyTunnel": {
			Manifests: []string{nginxManifest, tunnelManifest},
		},
		"TestBackendConfigPolicyTCPHealthCheckBanner": {
			Manifests: []string{tcpHealthCheckManifest},
		},
	}
	return &testingSuite{
		BaseTestingSuite: base.NewBaseTestingSuite(ctx, testInst, base.TestCase{Manifests: []string{backendsManifest}}, testCases),
	}
}

func (s *testingSuite) TestBackendConfigPolicy() {
	s.TestInstallation.AssertionsT(s.T()).EventuallyHTTPRouteCondition(
		s.Ctx,
		"example-route",
		"kgateway-base",
		gwv1.RouteConditionAccepted,
		metav1.ConditionTrue,
	)

	// Wait until Envoy has the example-svc cluster in its dynamic config.
	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, proxyObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
			clusters, err := adminClient.GetDynamicClusters(ctx)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get dynamic clusters")
			_, ok := clusters["kube_kgateway-base_example-svc_8080"]
			g.Expect(ok).To(gomega.BeTrue(), "example-svc cluster should be in Envoy xDS")
		}).WithTimeout(120 * time.Second).WithPolling(2 * time.Second).Should(gomega.Succeed())
	})

	// Should have a successful response
	common.BaseGateway.Send(
		s.T(),
		&testmatchers.HttpResponse{
			StatusCode: http.StatusOK,
			Body:       gomega.ContainSubstring(testdefaults.NginxResponse),
		},
		curl.WithHostHeader("example.com"),
		curl.WithPort(80),
	)

	// envoy config should reflect the backend config policy
	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, proxyObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
			clusters, err := adminClient.GetDynamicClusters(ctx)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get dynamic clusters from config dump")
			g.Expect(clusters).NotTo(gomega.BeEmpty())

			cluster, ok := clusters["kube_kgateway-base_example-svc_8080"]
			g.Expect(ok).To(gomega.BeTrue(), "cluster should be in list")
			g.Expect(cluster).NotTo(gomega.BeNil())
			g.Expect(cluster.PerConnectionBufferLimitBytes.Value).To(gomega.Equal(uint32(1024)))
			g.Expect(cluster.ConnectTimeout.Seconds).To(gomega.Equal(int64(5)))

			cfg, ok := cluster.GetTypedExtensionProtocolOptions()["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
			g.Expect(ok).To(gomega.BeTrue(), "http protocol options should be on cluster")
			g.Expect(cfg).NotTo(gomega.BeNil())

			httpProtocolOptions := &envoy_upstreams_v3.HttpProtocolOptions{}
			err = anypb.UnmarshalTo(cfg, httpProtocolOptions, proto.UnmarshalOptions{})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can unmarshal http protocol options")

			g.Expect(httpProtocolOptions.CommonHttpProtocolOptions.IdleTimeout.Seconds).To(gomega.Equal(int64(10)))
			g.Expect(httpProtocolOptions.CommonHttpProtocolOptions.MaxHeadersCount.Value).To(gomega.Equal(uint32(15)))
			g.Expect(httpProtocolOptions.CommonHttpProtocolOptions.MaxStreamDuration.Seconds).To(gomega.Equal(int64(30)))
			g.Expect(httpProtocolOptions.CommonHttpProtocolOptions.MaxRequestsPerConnection.Value).To(gomega.Equal(uint32(100)))

			// check that a BackendConfigPolicy for HTTP2 backend is applied
			// when only CommonHttpProtocolOptions is set
			h2cCluster, ok := clusters["kube_kgateway-base_httpbin-h2c_8080"]
			g.Expect(ok).To(gomega.BeTrue(), "cluster should be in list")
			g.Expect(h2cCluster).NotTo(gomega.BeNil())

			cfg, ok = h2cCluster.GetTypedExtensionProtocolOptions()["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
			g.Expect(ok).To(gomega.BeTrue(), "http protocol options should be on cluster")
			g.Expect(cfg).NotTo(gomega.BeNil())

			http2ProtocolOptions := &envoy_upstreams_v3.HttpProtocolOptions{}
			err = anypb.UnmarshalTo(cfg, http2ProtocolOptions, proto.UnmarshalOptions{})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can unmarshal http protocol options")

			g.Expect(http2ProtocolOptions.CommonHttpProtocolOptions.IdleTimeout.Seconds).To(gomega.Equal(int64(12)))
			g.Expect(http2ProtocolOptions.CommonHttpProtocolOptions.MaxHeadersCount.Value).To(gomega.Equal(uint32(17)))
			g.Expect(http2ProtocolOptions.CommonHttpProtocolOptions.MaxStreamDuration.Seconds).To(gomega.Equal(int64(32)))
			g.Expect(http2ProtocolOptions.CommonHttpProtocolOptions.MaxRequestsPerConnection.Value).To(gomega.Equal(uint32(102)))

			// check that a BackendConfigPolicy for HTTP1 backend is applied
			// when only CommonHttpProtocolOptions is set
			http1Cluster, ok := clusters["kube_kgateway-base_httpbin_8080"]
			g.Expect(ok).To(gomega.BeTrue(), "cluster should be in list")
			g.Expect(http1Cluster).NotTo(gomega.BeNil())

			cfg, ok = http1Cluster.GetTypedExtensionProtocolOptions()["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
			g.Expect(ok).To(gomega.BeTrue(), "http protocol options should be on cluster")
			g.Expect(cfg).NotTo(gomega.BeNil())

			http1ProtocolOptions := &envoy_upstreams_v3.HttpProtocolOptions{}
			err = anypb.UnmarshalTo(cfg, http1ProtocolOptions, proto.UnmarshalOptions{})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can unmarshal http protocol options")

			g.Expect(http1ProtocolOptions.CommonHttpProtocolOptions.IdleTimeout.Seconds).To(gomega.Equal(int64(11)))
			g.Expect(http1ProtocolOptions.CommonHttpProtocolOptions.MaxHeadersCount.Value).To(gomega.Equal(uint32(16)))
			g.Expect(http1ProtocolOptions.CommonHttpProtocolOptions.MaxStreamDuration.Seconds).To(gomega.Equal(int64(31)))
			g.Expect(http1ProtocolOptions.CommonHttpProtocolOptions.MaxRequestsPerConnection.Value).To(gomega.Equal(uint32(101)))
		}).
			WithContext(ctx).
			WithTimeout(time.Second * 10).
			WithPolling(time.Millisecond * 200).
			Should(gomega.Succeed())
	})
}

func (s *testingSuite) TestBackendConfigPolicyDNS() {
	s.TestInstallation.AssertionsT(s.T()).EventuallyHTTPRouteCondition(
		s.Ctx,
		"dns-route",
		"kgateway-base",
		gwv1.RouteConditionAccepted,
		metav1.ConditionTrue,
	)

	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, proxyObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
			clusters, err := adminClient.GetDynamicClusters(ctx)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get dynamic clusters")

			cluster, ok := clusters["backend_kgateway-base_dns-backend_0"]
			g.Expect(ok).To(gomega.BeTrue(), "dns backend cluster should be in Envoy xDS")
			g.Expect(cluster).NotTo(gomega.BeNil())

			clusterType := cluster.GetClusterType()
			g.Expect(clusterType).NotTo(gomega.BeNil(), "dns backend should use a custom cluster type")
			g.Expect(clusterType.GetName()).To(gomega.Equal("envoy.clusters.dns"))

			dnsCluster := &envoydnsv3.DnsCluster{}
			err = clusterType.GetTypedConfig().UnmarshalTo(dnsCluster)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can unmarshal dns cluster config")
			g.Expect(dnsCluster.GetDnsRefreshRate().AsDuration()).To(gomega.Equal(60 * time.Second))
			g.Expect(dnsCluster.GetDnsJitter().AsDuration()).To(gomega.Equal(15 * time.Second))
		}).
			WithContext(ctx).
			WithTimeout(30 * time.Second).
			WithPolling(200 * time.Millisecond).
			Should(gomega.Succeed())
	})
}

func (s *testingSuite) TestBackendConfigPolicyTLSInsecureSkipVerify() {
	common.BaseGateway.Send(
		s.T(),
		&testmatchers.HttpResponse{
			StatusCode: http.StatusOK,
		},
		curl.WithPath("/"),
		curl.WithPort(80),
		curl.WithHeadersOnly(),
	)
}

func (s *testingSuite) TestBackendConfigPolicySimpleTLS() {
	common.BaseGateway.Send(
		s.T(),
		&testmatchers.HttpResponse{
			StatusCode: http.StatusOK,
		},
		curl.WithPath("/"),
		curl.WithPort(80),
		curl.WithHeadersOnly(),
	)
}

func (s *testingSuite) TestBackendConfigPolicyTLSSystemCA() {
	// self-signed upstream should fail when using system CA certificates
	common.BaseGateway.Send(
		s.T(),
		&testmatchers.HttpResponse{
			StatusCode: http.StatusServiceUnavailable, // 503 expected on TLS validation failure
		},
		curl.WithPort(80),
		curl.WithHeadersOnly(),
	)
}

// TestBackendConfigPolicyTLSSystemCASNI verifies that a policy validating against the
// system CA certificates with sni set checks the backend certificate against the SNI
// that is sent: the policy's sni for a Service, and each request's host for a dynamic
// forward proxy Backend. The gateway's proxy trusts the test CA that issued the
// backend certificates (see system-ca-sni.yaml).
func (s *testingSuite) TestBackendConfigPolicyTLSSystemCASNI() {
	gw := common.NewGateway(s.Ctx, s.T(), s.TestInstallation, types.NamespacedName{
		Name:      systemCAGatewayObjectMeta.Name,
		Namespace: systemCAGatewayObjectMeta.Namespace,
	})

	servedBy := func(name string) *testmatchers.HttpResponse {
		return &testmatchers.HttpResponse{
			StatusCode: http.StatusOK,
			Body:       gomega.ContainSubstring("served-by " + name),
		}
	}
	// The upstream connection fails. Which check rejected it is asserted separately
	// from the cluster's ssl.fail_verify_san counter.
	connectFailed := &testmatchers.HttpResponse{
		StatusCode: http.StatusServiceUnavailable,
		Body:       gomega.ContainSubstring("upstream connect error"),
	}

	// The successful cases run first: they also show that the proxy trusts the test CA,
	// so the failures that follow come from the name checks, not the chain.
	testCases := []struct {
		name    string
		path    string
		host    string
		headers map[string]string
		want    *testmatchers.HttpResponse
		// failVerifySANCluster is the stats name of the cluster whose certificate
		// SAN check must have failed, if the request is expected to fail.
		failVerifySANCluster string
	}{
		{
			name: "service certificate valid for the policy sni",
			path: "/tls-a",
			want: servedBy("tls-a"),
		},
		{
			name: "dynamic forward proxy checks the request host, not the policy sni",
			path: "/dfp",
			host: "tls-b.kgateway-base.svc.cluster.local:443",
			want: servedBy("tls-b"),
		},
		{
			name: "dynamic forward proxy rejects a certificate for another host",
			path: "/dfp",
			host: "tls-c.kgateway-base.svc.cluster.local:443",
			want: connectFailed,
			// the dynamic forward proxy's per-host sub-cluster
			failVerifySANCluster: "DFPCluster_tls-c.kgateway-base.svc.cluster.local_443",
		},
		{
			name:                 "service rejects a certificate not valid for the policy sni",
			path:                 "/tls-b-policy-a",
			want:                 connectFailed,
			failVerifySANCluster: "kube_kgateway-base_tls-b-policy-a_443",
		},
		{
			name:                 "service still applies explicit verifySubjectAltNames",
			path:                 "/tls-a-sans",
			want:                 connectFailed,
			failVerifySANCluster: "kube_kgateway-base_tls-a-sans_443",
		},
		{
			name: "autoHostSni sends each priority group host its own SNI",
			path: "/pg-primary",
			want: servedBy("tls-a"),
		},
		{
			name: "autoHostSni fails over to a priority group whose health checks send its own SNI",
			path: "/pg-failover",
			want: servedBy("tls-b"),
			// group 0's health checks reject the certificate tls-d serves
			failVerifySANCluster: "backend_kgateway-base_auto-sni-failover_0",
		},
		{
			name:    "autoSni sends the header's value as the SNI",
			path:    "/auto-sni",
			headers: map[string]string{"x-upstream-sni": "tls-b.kgateway-base.svc.cluster.local"},
			want:    servedBy("tls-b"),
		},
		{
			name:                 "autoSni checks the certificate against the header's value",
			path:                 "/auto-sni",
			headers:              map[string]string{"x-upstream-sni": "tls-a.kgateway-base.svc.cluster.local"},
			want:                 connectFailed,
			failVerifySANCluster: "kube_kgateway-base_tls-b-auto-sni_443",
		},
	}
	for _, tc := range testCases {
		s.Run(tc.name, func() {
			opts := []curl.Option{curl.WithPort(8080), curl.WithPath(tc.path), curl.WithHeaders(tc.headers)}
			if tc.host != "" {
				opts = append(opts, curl.WithHostHeader(tc.host))
			}
			gw.SendWithRetry(s.Ctx, s.T(), tc.want, []retry.Option{retry.Timeout(60 * time.Second)}, opts...)
			if tc.failVerifySANCluster != "" {
				s.assertFailVerifySAN(tc.failVerifySANCluster)
			}
		})
	}
}

// assertFailVerifySAN asserts that the system-ca-gw proxy rejected a certificate for
// the named cluster because of its SAN, rather than its chain or the connection.
func (s *testingSuite) assertFailVerifySAN(cluster string) {
	stat := "cluster." + cluster + ".ssl.fail_verify_san"
	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, systemCAGatewayObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
			out, err := adminClient.GetStats(ctx, map[string]string{
				"format": "json",
				"filter": "^" + regexp.QuoteMeta(stat) + "$",
			})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get envoy stats")

			var resp map[string][]adminv3.SimpleMetric
			g.Expect(json.Unmarshal([]byte(out), &resp)).To(gomega.Succeed(), "can unmarshal envoy stats response")
			stats := resp["stats"]
			g.Expect(stats).To(gomega.HaveLen(1), "expected the %s stat", stat)
			g.Expect(stats[0].GetValue()).To(gomega.BeNumerically(">", 0), "expected %s to count the rejected certificate", stat)
		}).WithTimeout(20 * time.Second).WithPolling(time.Second).Should(gomega.Succeed())
	})
}

func (s *testingSuite) TestBackendConfigPolicyOutlierDetection() {
	// This test assumes that the `outlierDetectionManifest` sets up a
	// deployment with two httpbin pods, and we always ask them to respond with
	// HTTP 503. OutlierDetection::MaxEjectionPercent will therefore govern how
	// many backends are rejected. We use the 'stats' API in Envoy to verify
	// that rejection functions as expected.

	// Send enough requests to trigger outlier detection (see `Consecutive5xx`)
	numOkRequests := 10
	for i := range 2 * numOkRequests {
		expectedStatusCode := 503
		if i < numOkRequests {
			// Let's not go into panic mode (see `lb_healthy_panic`). This may
			// be unnecessary, but is more realistic than a service that never
			// had any success.
			expectedStatusCode = 200
		}
		path := fmt.Sprintf("/status/%v", expectedStatusCode)
		common.BaseGateway.Send(
			s.T(),
			&testmatchers.HttpResponse{
				StatusCode: expectedStatusCode,
			},
			curl.WithHostHeader("httpbin.example.com"),
			curl.WithPort(80),
			curl.WithPath(path),
		)

		time.Sleep(10 * time.Millisecond) // see also OutlierDetection.Interval
	}

	// envoy must have time to eject, so let's be a little slower just to
	// decrease the probability of a flaky test:
	time.Sleep(250 * time.Millisecond)

	// Check envoy stats to verify that outlier detection has ejected
	// floor(0.51 * |replicas|) = floor(1.02) = 1 backends.
	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, proxyObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
			metricPrefix := "cluster.kube_kgateway-base_httpbin_8080"
			out, err := adminClient.GetStats(ctx, map[string]string{
				// see https://www.envoyproxy.io/docs/envoy/latest/operations/admin#get--stats
				"format": "json",
				"filter": fmt.Sprintf("^%s.outlier_detection.ejections_total", metricPrefix),
			})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get envoy stats")

			var resp map[string][]adminv3.SimpleMetric
			err = json.Unmarshal([]byte(out), &resp)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can unmarshal envoy stats response")

			stats := resp["stats"]
			g.Expect(stats).To(gomega.HaveLen(1), "expected 1 matching stats result")
			g.Expect(stats[0].GetName()).To(gomega.HavePrefix(metricPrefix))
			g.Expect(stats[0].GetValue()).To(gomega.Equal(uint64(1)))
			// If this fails, be aware of `lb_healthy_panic`.
		}).WithTimeout(20 * time.Second).WithPolling(time.Second).Should(gomega.Succeed())
	})
}

// TestBackendConfigPolicyTCPHealthCheckBanner verifies that a receive-only TCP
// health check keeps passing against a server that sends its banner once per
// connection and keeps the connection open. If Envoy reused the health check
// connection, every probe after the first would wait for a second banner and
// time out.
func (s *testingSuite) TestBackendConfigPolicyTCPHealthCheckBanner() {
	metricPrefix := "cluster.kube_kgateway-base_tcp-banner_2525.health_check"
	s.TestInstallation.AssertionsT(s.T()).AssertEnvoyAdminApi(s.Ctx, proxyObjectMeta, func(ctx context.Context, adminClient *admincli.Client) {
		g := s.TestInstallation.AssertionsT(s.T()).Gomega
		getCounts := func(g gomega.Gomega) (success, failure uint64) {
			out, err := adminClient.GetStats(ctx, map[string]string{
				"format": "json",
				"filter": fmt.Sprintf("^%s\\.(success|failure)$", metricPrefix),
			})
			g.Expect(err).NotTo(gomega.HaveOccurred(), "can get envoy stats")
			var resp map[string][]adminv3.SimpleMetric
			g.Expect(json.Unmarshal([]byte(out), &resp)).To(gomega.Succeed(), "can unmarshal envoy stats response")
			stats := resp["stats"]
			for i := range stats {
				switch stats[i].GetName() {
				case metricPrefix + ".success":
					success = stats[i].GetValue()
				case metricPrefix + ".failure":
					failure = stats[i].GetValue()
				}
			}
			return success, failure
		}

		// Wait for the first successful probe. Probes before the backend was
		// reachable may have failed, so take the failure count as a baseline.
		var baseSuccess, baseFailure uint64
		g.Eventually(func(g gomega.Gomega) {
			baseSuccess, baseFailure = getCounts(g)
			g.Expect(baseSuccess).To(gomega.BeNumerically(">=", 1), "first health check probe should succeed")
		}).WithTimeout(30 * time.Second).WithPolling(time.Second).Should(gomega.Succeed())

		// The probes that follow (interval 1s, timeout 500ms) must all succeed.
		g.Eventually(func(g gomega.Gomega) {
			success, failure := getCounts(g)
			g.Expect(failure).To(gomega.Equal(baseFailure), "no health check probe should fail after the first success")
			g.Expect(success).To(gomega.BeNumerically(">=", baseSuccess+3), "consecutive health check probes should succeed")
		}).WithTimeout(15 * time.Second).WithPolling(500 * time.Millisecond).Should(gomega.Succeed())
	})
}

func (s *testingSuite) TestBackendConfigPolicyUpstreamProxyProtocol() {
	// This test deploys nginx configured to accept only PROXY protocol connections.
	// If the BackendConfigPolicy correctly enables upstream proxy protocol on Envoy,
	// nginx will accept the connection and respond with 200. Without proxy protocol,
	// nginx would reject the connection with a 400 error.
	// The nginx config also echoes back the client address received via PROXY protocol
	// in the X-Proxy-Protocol-Addr response header.
	common.BaseGateway.Send(
		s.T(),
		&testmatchers.HttpResponse{
			StatusCode: http.StatusOK,
			Body:       gomega.ContainSubstring("proxy-protocol-ok"),
			Headers: map[string]any{
				"X-Proxy-Protocol-Addr": gomega.Not(gomega.BeEmpty()),
			},
		},
		curl.WithHostHeader("example.com"),
		curl.WithPort(80),
	)
}

// TestBackendConfigPolicyTunnel verifies that traffic to a Backend goes through
// its HTTP CONNECT proxy.
func (s *testingSuite) TestBackendConfigPolicyTunnel() {
	for _, path := range []string{"/http", "/https"} {
		common.BaseGateway.Send(
			s.T(),
			&testmatchers.HttpResponse{
				StatusCode: http.StatusOK,
				Body:       gomega.ContainSubstring(testdefaults.NginxResponse),
			},
			curl.WithHostHeader("tunnel.example.com"),
			curl.WithPath(path),
			curl.WithPort(80),
		)
	}

	for _, path := range []string{"/rejected", "/proxy-down"} {
		common.BaseGateway.SendEventuallyConsistent(
			s.Ctx,
			s.T(),
			&testmatchers.HttpResponse{
				StatusCode: http.StatusServiceUnavailable,
			},
			curl.WithHostHeader("tunnel.example.com"),
			curl.WithPath(path),
			curl.WithPort(80),
		)
	}
}

const (
	kgatewayControllerName = "kgateway.dev/kgateway"
	otherControllerName    = "other-controller.example.com/controller"
)

// TestBackendConfigPolicyClearStaleStatus verifies that stale status is cleared when targetRef becomes invalid
func (s *testingSuite) TestBackendConfigPolicyClearStaleStatus() {
	// Test applies setup.yaml via BeforeTest which includes "example-policy" targeting Service "example-svc"
	// Add fake ancestor status from another controller
	s.addAncestorStatus("example-policy", "kgateway-base", otherControllerName)

	// Verify both kgateway and other controller statuses exist
	s.assertAncestorStatuses("example-svc", map[string]bool{
		kgatewayControllerName: true,
		otherControllerName:    true,
	})

	// Apply policy with missing service target
	err := s.TestInstallation.ClusterContext.Manifests().ApplyFiles(missingTargetManifest)
	s.Require().NoError(err)

	// Verify kgateway status cleared, other remains
	s.assertAncestorStatuses("example-svc", map[string]bool{
		kgatewayControllerName: false,
		otherControllerName:    true,
	})

	// The missing target is reported on the policy's StatusSummary ancestor instead
	s.assertTargetNotFound("example-policy", "kgateway-base", "Service kgateway-base/missing-svc not found")

	// Pointing the targetRef back at the Service retracts the StatusSummary entry and restores
	// the Service ancestor, still without touching the other controller's ancestor
	s.ApplyManifests(&base.TestCase{Manifests: []string{setupManifest}})
	s.assertNoStatusSummary("example-policy", "kgateway-base")
	s.assertAncestorStatuses("example-svc", map[string]bool{
		kgatewayControllerName: true,
		otherControllerName:    true,
	})
	// AfterTest() handles cleanup automatically
}

// assertNoStatusSummary verifies the policy no longer carries a kgateway StatusSummary ancestor.
func (s *testingSuite) assertNoStatusSummary(policyName, policyNamespace string) {
	currentTimeout, pollingInterval := helpers.GetTimeouts()
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		policy := &kgateway.BackendConfigPolicy{}
		err := s.TestInstallation.ClusterContext.Client.Get(
			s.Ctx,
			types.NamespacedName{Name: policyName, Namespace: policyNamespace},
			policy,
		)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		for _, ancestor := range policy.Status.Ancestors {
			g.Expect(string(ancestor.ControllerName) == kgatewayControllerName &&
				reporter.IsPolicyStatusSummaryAncestorRef(ancestor.AncestorRef)).To(gomega.BeFalse(),
				"policy should no longer report a StatusSummary ancestor: %+v", ancestor)
		}
	}, currentTimeout, pollingInterval).Should(gomega.Succeed())
}

// assertTargetNotFound verifies the policy reports the given unresolved target on its
// StatusSummary ancestor with Accepted=False/TargetNotFound.
func (s *testingSuite) assertTargetNotFound(policyName, policyNamespace, expectedMessage string) {
	currentTimeout, pollingInterval := helpers.GetTimeouts()
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		policy := &kgateway.BackendConfigPolicy{}
		err := s.TestInstallation.ClusterContext.Client.Get(
			s.Ctx,
			types.NamespacedName{Name: policyName, Namespace: policyNamespace},
			policy,
		)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		var accepted *metav1.Condition
		for _, ancestor := range policy.Status.Ancestors {
			if string(ancestor.ControllerName) == kgatewayControllerName &&
				reporter.IsPolicyStatusSummaryAncestorRef(ancestor.AncestorRef) {
				accepted = meta.FindStatusCondition(ancestor.Conditions, string(shared.PolicyConditionAccepted))
				break
			}
		}
		g.Expect(accepted).NotTo(gomega.BeNil(), "policy should report a StatusSummary ancestor")
		g.Expect(accepted.Status).To(gomega.Equal(metav1.ConditionFalse))
		g.Expect(accepted.Reason).To(gomega.Equal(string(shared.PolicyReasonTargetNotFound)))
		g.Expect(accepted.Message).To(gomega.ContainSubstring(expectedMessage))
	}, currentTimeout, pollingInterval).Should(gomega.Succeed())
}

func (s *testingSuite) addAncestorStatus(policyName, policyNamespace, controllerName string) {
	currentTimeout, pollingInterval := helpers.GetTimeouts()
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		policy := &kgateway.BackendConfigPolicy{}
		err := s.TestInstallation.ClusterContext.Client.Get(
			s.Ctx,
			types.NamespacedName{Name: policyName, Namespace: policyNamespace},
			policy,
		)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// Add fake ancestor status
		fakeStatus := gwv1.PolicyAncestorStatus{
			AncestorRef: gwv1.ParentReference{
				Group: func() *gwv1.Group { g := gwv1.Group(""); return &g }(),
				Kind:  func() *gwv1.Kind { k := gwv1.Kind("Service"); return &k }(),
				Name:  "example-svc",
			},
			ControllerName: gwv1.GatewayController(controllerName),
			Conditions: []metav1.Condition{
				{
					Type:               string(shared.PolicyConditionAccepted),
					Status:             metav1.ConditionTrue,
					Reason:             string(shared.PolicyReasonValid),
					Message:            "Accepted by fake controller",
					LastTransitionTime: metav1.Now(),
				},
			},
		}

		policy.Status.Ancestors = append(policy.Status.Ancestors, fakeStatus)
		err = s.TestInstallation.ClusterContext.Client.Status().Update(s.Ctx, policy)
		g.Expect(err).NotTo(gomega.HaveOccurred())
	}, currentTimeout, pollingInterval).Should(gomega.Succeed())
}

func (s *testingSuite) assertAncestorStatuses(ancestorName string, expectedControllers map[string]bool) {
	currentTimeout, pollingInterval := helpers.GetTimeouts()
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		policy := &kgateway.BackendConfigPolicy{}
		err := s.TestInstallation.ClusterContext.Client.Get(
			s.Ctx,
			types.NamespacedName{Name: "example-policy", Namespace: "kgateway-base"},
			policy,
		)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		foundControllers := make(map[string]bool)
		for _, ancestor := range policy.Status.Ancestors {
			if string(ancestor.AncestorRef.Name) == ancestorName {
				foundControllers[string(ancestor.ControllerName)] = true
			}
		}

		for controller, shouldExist := range expectedControllers {
			exists := foundControllers[controller]
			if shouldExist {
				g.Expect(exists).To(gomega.BeTrue(), "Expected controller %s to exist in status", controller)
			} else {
				g.Expect(exists).To(gomega.BeFalse(), "Expected controller %s to not exist in status", controller)
			}
		}
	}, currentTimeout, pollingInterval).Should(gomega.Succeed())
}
