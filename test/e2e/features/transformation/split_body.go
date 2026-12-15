//go:build e2e

package transformation

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"golang.org/x/net/http2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils/portforward"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/defaults"
	"github.com/kgateway-dev/kgateway/v2/test/testutils"
)

// framedBody returns each part from its own Read, so the HTTP/2 transport
// writes and flushes one DATA frame per part. The last part is returned with
// io.EOF, which puts END_STREAM on the frame that carries it instead of on a
// trailing empty frame. The pause before each later part lets Envoy buffer the
// earlier frames before the last one arrives.
type framedBody struct {
	parts []string
	pause time.Duration
	next  int
}

func (b *framedBody) Read(p []byte) (int, error) {
	if b.next >= len(b.parts) {
		return 0, io.EOF
	}
	if b.next > 0 {
		time.Sleep(b.pause)
	}
	n := copy(p, b.parts[b.next])
	b.next++
	if b.next == len(b.parts) {
		return n, io.EOF
	}
	return n, nil
}

// splitBodyTestCases are the DATA frame layouts both directions are tested with.
var splitBodyTestCases = []struct {
	name  string
	parts []string
}{
	{name: "one-frame", parts: []string{"first-second"}},
	{name: "two-frames", parts: []string{"first-", "second"}},
	{name: "three-frames", parts: []string{"first-", "middle-", "last"}},
}

// splitBodyPause lets Envoy buffer the earlier frames before the last one arrives.
const splitBodyPause = 500 * time.Millisecond

// startH2CGatewayClient port-forwards to the gateway and returns its address and
// a prior-knowledge h2c client, so the client controls the DATA frame boundaries.
func (s *testingSuite) startH2CGatewayClient() (string, *http.Client) {
	pf, err := s.TestInstallation.ClusterContext.Cli.StartPortForward(s.Ctx,
		portforward.WithDeployment(proxyObjectMeta.Name, proxyObjectMeta.Namespace),
		portforward.WithRemotePort(8080),
	)
	s.Require().NoError(err, "start gateway port-forward")
	testutils.Cleanup(s.T(), func() {
		pf.Close()
		pf.WaitForStop()
	})

	transport := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	testutils.Cleanup(s.T(), transport.CloseIdleConnections)
	return pf.Address(), &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

// TestRequestBodySplitAcrossDataFrames: a body transformation must render the
// whole request body when the final DATA frame carries data.
func (s *testingSuite) TestRequestBodySplitAcrossDataFrames() {
	s.assertPodsRunning()
	address, client := s.startH2CGatewayClient()

	send := func(g gomega.Gomega, parts ...string) string {
		body := &framedBody{parts: parts, pause: splitBodyPause}
		req, err := http.NewRequestWithContext(s.Ctx, http.MethodPost,
			"http://"+address+"/anything", body)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "create request")
		req.Host = "example-split-body.com"
		// Without a text type the backend echoes the body base64-encoded.
		req.Header.Set("Content-Type", "text/plain")
		req.ContentLength = int64(len(strings.Join(parts, "")))

		resp, err := client.Do(req)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "send HTTP/2 request through gateway")
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "read response")
		g.Expect(resp.StatusCode).To(gomega.Equal(http.StatusOK), "response body: %s", data)
		g.Expect(resp.ProtoMajor).To(gomega.Equal(2), "use HTTP/2 downstream")

		var echoed struct {
			Data string `json:"data"`
		}
		g.Expect(json.Unmarshal(data, &echoed)).To(gomega.Succeed(), "decode backend echo: %s", data)
		return echoed.Data
	}

	for _, tc := range splitBodyTestCases {
		s.T().Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			g.Eventually(func(g gomega.Gomega) {
				// Without the fix the last frame follows the rendered body
				// untransformed, e.g. "[first-]second".
				g.Expect(send(g, tc.parts...)).To(gomega.Equal("["+strings.Join(tc.parts, "")+"]"),
					"the transformation must render every DATA frame")
				g.Expect(send(g, "follow-up")).To(gomega.Equal("[follow-up]"),
					"a later request must not be affected by the earlier one")
			}, 30*time.Second, time.Second).Should(gomega.Succeed())
		})
	}
}

// TestResponseBodySplitAcrossDataFrames: a body transformation must render the
// whole response body when the final DATA frame carries data. The h2c-frames
// backend sends each part as its own DATA frame over HTTP/2 upstream; an
// HTTP/1 upstream always ends the stream with an empty DATA callback instead.
func (s *testingSuite) TestResponseBodySplitAcrossDataFrames() {
	s.assertPodsRunning()
	s.TestInstallation.AssertionsT(s.T()).EventuallyPodsRunning(s.Ctx, defaults.H2cFramesService.Namespace,
		metav1.ListOptions{LabelSelector: defaults.H2cFramesLabelSelector})
	address, client := s.startH2CGatewayClient()

	send := func(g gomega.Gomega, end string, parts ...string) string {
		query := url.Values{"part": parts, "pause": {splitBodyPause.String()}, "end": {end}}
		req, err := http.NewRequestWithContext(s.Ctx, http.MethodGet,
			"http://"+address+"/frames?"+query.Encode(), nil)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "create request")
		req.Host = "example-split-response-body.com"

		resp, err := client.Do(req)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "send HTTP/2 request through gateway")
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		g.Expect(err).NotTo(gomega.HaveOccurred(), "read response")
		g.Expect(resp.StatusCode).To(gomega.Equal(http.StatusOK), "response body: %s", data)
		return string(data)
	}

	for _, tc := range splitBodyTestCases {
		// "data" puts END_STREAM on the last DATA frame; "empty" and "trailers"
		// end the stream after it and must give the same result.
		for _, end := range []string{"data", "empty", "trailers"} {
			s.T().Run(tc.name+"-end-"+end, func(t *testing.T) {
				g := gomega.NewWithT(t)
				g.Eventually(func(g gomega.Gomega) {
					// Without the fix the last frame follows the rendered body
					// untransformed, e.g. "[first-]second".
					g.Expect(send(g, end, tc.parts...)).To(gomega.Equal("["+strings.Join(tc.parts, "")+"]"),
						"the transformation must render every DATA frame")
					g.Expect(send(g, "data", "follow-up")).To(gomega.Equal("[follow-up]"),
						"a later response must not be affected by the earlier one")
				}, 30*time.Second, time.Second).Should(gomega.Succeed())
			})
		}
	}
}
