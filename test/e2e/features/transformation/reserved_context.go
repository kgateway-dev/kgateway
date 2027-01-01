//go:build e2e

package transformation

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils/portforward"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

// TestJSONBodyCannotOverwriteReservedContext:
// JSON fields must not replace the headers, cookies, or body context used by
// template functions. These assertions fail with attacker-controlled values on
// vulnerable Rustformation builds, while the ordinary JSON field still renders.
func (s *testingSuite) TestJSONBodyCannotOverwriteReservedContext() {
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

	transport := &http.Transport{}
	testutils.Cleanup(s.T(), transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	for _, direction := range []string{"request", "response"} {
		s.T().Run(direction, func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				key   string
				value any
			}{
				{name: "ordinary-json"},
				{
					name: "header", key: "headers.jinja.dev.kgateway",
					value: map[string][]string{
						"x-trusted-identity": {"forged-identity"},
						"content-type":       {"application/x-forged"},
					},
				},
				{
					name: "request-header", key: "request_headers.jinja.dev.kgateway",
					value: map[string][]string{"x-trusted-identity": {"forged-identity"}},
				},
				{
					name: "cookie", key: "cookies.jinja.dev.kgateway",
					value: map[string]string{"Session": "forged-session"},
				},
				{
					name: "cookie-i", key: "cookies_i.jinja.dev.kgateway",
					value: map[string]string{"session": "forged-session"},
				},
				{
					name: "context", key: "context.jinja.dev.kgateway",
					value: map[string]string{"model": "forged-model"},
				},
				{
					name: "body", key: "body.jinja.dev.kgateway",
					value: "forged-body",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					g := gomega.NewWithT(t)
					payload := map[string]any{"model": "gpt-4"}
					if tc.key != "" {
						payload[tc.key] = tc.value
					}
					body, err := json.Marshal(payload)
					g.Expect(err).To(gomega.Succeed(), "encode JSON body")

					assert := func(g gomega.Gomega) {
						method, path, requestBody := http.MethodPost, "/anything", string(body)
						if direction == "response" {
							// go-httpbin's base64 endpoint serves the decoded payload
							// verbatim, simulating an untrusted upstream JSON body.
							method = http.MethodGet
							path = "/base64/" + base64.URLEncoding.EncodeToString(body)
							requestBody = ""
						}
						req, err := http.NewRequestWithContext(s.Ctx, method,
							"http://"+pf.Address()+path, strings.NewReader(requestBody))
						g.Expect(err).To(gomega.Succeed(), "create request")
						req.Host = "reserved-context-" + direction + ".example.com"
						req.Header.Set("Content-Type", "application/json")
						req.Header.Set("X-Trusted-Identity", "original-identity")
						req.Header.Set("Cookie", "Session=original-session")

						resp, err := client.Do(req)
						g.Expect(err).To(gomega.Succeed(), "send request through gateway")
						defer resp.Body.Close()
						data, err := io.ReadAll(resp.Body)
						g.Expect(err).To(gomega.Succeed(), "read response")
						g.Expect(resp.StatusCode).To(gomega.Equal(http.StatusOK), "response body: %s", data)

						headers, renderedBody := resp.Header, string(data)
						expectedHeader := resp.Header.Get("Content-Type")
						if direction == "request" {
							var echoed struct {
								Headers http.Header `json:"headers"`
								Data    string      `json:"data"`
							}
							g.Expect(json.Unmarshal(data, &echoed)).To(gomega.Succeed(), "decode backend echo")
							headers, renderedBody = echoed.Headers, echoed.Data
							expectedHeader = "original-identity"
						}
						g.Expect(expectedHeader).NotTo(gomega.BeEmpty(), "original header must be present")
						g.Expect(headers.Get("X-Model")).To(gomega.Equal("gpt-4"), "ordinary JSON fields must still render")
						// The body template uses context(), so Rustformation does not
						// populate body() state. JSON must not supply a forged fallback.
						g.Expect(headers.Get("X-From-Body")).To(gomega.BeEmpty(), "body() must not read a reserved JSON field when its state is absent")
						g.Expect(headers.Get("X-From-Header")).To(gomega.Equal(expectedHeader), "header() must use original headers")
						g.Expect(headers.Get("X-From-Request-Header")).To(gomega.Equal("original-identity"), "request_header() must use original request headers")
						g.Expect(headers.Get("X-From-Cookie")).To(gomega.Equal("original-session"), "get_cookie() must use original cookies")
						g.Expect(headers.Get("X-From-Cookie-I")).To(gomega.Equal("original-session"), "get_cookie_i() must use original cookies")
						g.Expect(renderedBody).To(gomega.MatchJSON(`{"model":"gpt-4"}`), "context() must refer to the full parsed body")
					}
					if tc.key == "" {
						// Wait for the route and transformation before sending attacks.
						g.Eventually(assert, 30*time.Second, time.Second).Should(gomega.Succeed())
					} else {
						assert(g)
					}
				})
			}
		})
	}
}
