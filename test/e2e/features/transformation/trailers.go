//go:build e2e

package transformation

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"golang.org/x/net/http2"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils/portforward"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

// TestTransformationWithTrailers: buffering transforms must run even when trailers,
// rather than DATA, end the stream.
func (s *testingSuite) TestTransformationWithTrailers() {
	s.assertPodsRunning()

	pf, err := s.TestInstallation.ClusterContext.Cli.StartPortForward(s.Ctx,
		portforward.WithDeployment(proxyObjectMeta.Name, proxyObjectMeta.Namespace),
		portforward.WithRemotePort(8080),
	)
	s.Require().NoError(err, "start gateway port-forward")
	testutils.Cleanup(s.T(), func() {
		pf.Close()
		pf.WaitForStop()
	})

	// HTTP/2 supports downstream request trailers without enabling HTTP/1
	// trailers on the listener. curl cannot send request trailers.
	transport := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	testutils.Cleanup(s.T(), transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	for _, tc := range []struct {
		name             string
		requestTrailers  bool
		responseTrailers bool
	}{
		{name: "no-trailers"},
		{name: "request-trailers", requestTrailers: true},
		{name: "response-trailers", responseTrailers: true},
		{name: "request-and-response-trailers", requestTrailers: true, responseTrailers: true},
	} {
		s.T().Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			path := "/anything"
			if tc.responseTrailers {
				path = "/trailers?x-response-end=complete"
			}
			g.Eventually(func(g gomega.Gomega) {
				const body = `{"message":"hello"}`
				req, err := http.NewRequestWithContext(s.Ctx, http.MethodPost,
					"http://"+pf.Address()+path, strings.NewReader(body))
				g.Expect(err).NotTo(gomega.HaveOccurred(), "create request")
				req.Host = "example-trailers.com"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Forwarded-User", "admin")
				if tc.requestTrailers {
					// A nonempty Trailer map makes Go send trailing HEADERS with
					// END_STREAM, leaving the final DATA frame without END_STREAM.
					req.ContentLength = -1
					req.Trailer = http.Header{"X-Request-End": {"complete"}}
				}

				resp, err := client.Do(req)
				g.Expect(err).NotTo(gomega.HaveOccurred(), "send HTTP/2 request through gateway")
				defer resp.Body.Close()
				// Trailers are populated only after consuming the entire body.
				data, err := io.ReadAll(resp.Body)
				g.Expect(err).NotTo(gomega.HaveOccurred(), "read response and trailers")
				g.Expect(resp.StatusCode).To(gomega.Equal(http.StatusOK), "response body: %s", data)
				g.Expect(resp.ProtoMajor).To(gomega.Equal(2), "use HTTP/2 for downstream trailers")
				if tc.responseTrailers {
					g.Expect(resp.Trailer.Get("X-Response-End")).To(gomega.Equal("complete"),
						"backend response trailers must reach the client")
				}

				var echoed struct {
					Headers http.Header `json:"headers"`
					Data    string      `json:"data"`
				}
				g.Expect(json.Unmarshal(data, &echoed)).To(gomega.Succeed(), "decode backend echo")
				g.Expect(echoed.Data).To(gomega.Equal(body), "forward the buffered request body")
				g.Expect(echoed.Headers).NotTo(gomega.BeEmpty(), "backend must echo the request headers")
				g.Expect(echoed.Headers.Get("X-Forwarded-User")).To(gomega.BeEmpty(),
					"request transformation must strip the client identity even with trailers")
				g.Expect(resp.Header.Get("Access-Control-Allow-Credentials")).To(gomega.BeEmpty(),
					"response transformation must remove the backend header even with trailers")
				g.Expect(resp.Header.Get("X-Response-Transformed")).To(gomega.Equal("true"),
					"response transformation must run even with trailers")
			}, 30*time.Second, time.Second).Should(gomega.Succeed())
		})
	}
}
