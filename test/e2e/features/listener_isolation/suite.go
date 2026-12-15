//go:build e2e

package listener_isolation

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/onsi/gomega"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/utils/kubeutils/portforward"
	"github.com/kgateway-dev/kgateway/v2/test/e2e"
	testdefaults "github.com/kgateway-dev/kgateway/v2/test/e2e/defaults"
	"github.com/kgateway-dev/kgateway/v2/test/e2e/tests/base"
)

var _ e2e.NewSuiteFunc = NewTestingSuite

var (
	testdataDir          = filepath.Join(fsutils.MustGetThisDir(), "testdata")
	gatewayManifest      = filepath.Join(testdataDir, "gateway.yaml")
	wildcardCertManifest = filepath.Join(testdataDir, "wildcard-cert.yaml")
	adminCertManifest    = filepath.Join(testdataDir, "admin-cert.yaml")
	clientCAManifest     = filepath.Join(testdataDir, "client-ca.yaml")
	probePodManifest     = filepath.Join(testdataDir, "probe-pod.yaml")

	gatewayName = types.NamespacedName{Name: "gw-isolation", Namespace: "default"}
)

const (
	gatewayPort = 443

	// siteHost is served by the wildcard listener, which does not require a client certificate.
	siteHost = "site.example.com"
	// adminHost is served by the admin listener, which requires one.
	adminHost = "admin.example.com"

	adminListener = gwv1.SectionName("admin")

	wildcardCertCN = "*.example.com"
	adminCertCN    = adminHost

	// probeInterval is the pause between two probes while a Secret is removed.
	probeInterval = 50 * time.Millisecond
	// podProbeLoops is the number of probe loops in the probe pod.
	podProbeLoops = 4
	// requestTimeout bounds one request, including its TLS handshake.
	requestTimeout = 5 * time.Second
	// convergenceTimeout bounds the time Envoy may take to apply a removed Secret.
	convergenceTimeout = 30 * time.Second
)

// testingSuite checks the isolation of HTTPS listeners that share a port against a live Envoy:
// what a client gets for an authority on a connection that SNI gave to another listener, over HTTP/2
// and HTTP/1.1 connection reuse, and that removing the admin listener's server certificate or client CA
// closes connections for its hostname instead of handing them to the wildcard listener, at every point
// of the transition.
//
// Most requests go from the test process to the Gateway's Service through a port-forward, so the client
// controls SNI, ALPN, client certificates and connection reuse. A port-forward ends when the gateway
// resets one of its connections, which it does when it refuses a connection. So each connection the
// gateway may refuse gets a forward of its own (getRefusable): on a shared forward, the request after
// a refused one fails before it reaches the gateway, which would pass for another refusal. The probe
// that opens such connections every probeInterval runs in a pod instead.
type testingSuite struct {
	*base.BaseTestingSuite

	roots      *x509.CertPool
	clientCert tls.Certificate
	// forward carries the connections that the gateway is expected to answer.
	forward *forwarder
}

func NewTestingSuite(ctx context.Context, testInst *e2e.TestInstallation) suite.TestingSuite {
	setup := base.TestCase{
		Manifests: []string{
			probePodManifest,
			testdefaults.HttpbinManifest,
			wildcardCertManifest,
			adminCertManifest,
			clientCAManifest,
			gatewayManifest,
		},
	}
	testCases := map[string]*base.TestCase{
		"TestClientCertificateRequired": {},
		"TestReusedConnection":          {},
		"TestServerCertificateRemoval":  {},
		"TestClientCARemoval":           {},
	}
	return &testingSuite{
		BaseTestingSuite: base.NewBaseTestingSuite(ctx, testInst, setup, testCases),
	}
}

func (s *testingSuite) SetupSuite() {
	s.BaseTestingSuite.SetupSuite()
	if s.SkipSuite() {
		return
	}

	caPEM, err := os.ReadFile(filepath.Join(testdataDir, "certs", "ca.crt"))
	s.Require().NoError(err)
	s.roots = x509.NewCertPool()
	s.Require().True(s.roots.AppendCertsFromPEM(caPEM), "parse the test CA")

	s.clientCert, err = tls.LoadX509KeyPair(
		filepath.Join(testdataDir, "certs", "client.crt"),
		filepath.Join(testdataDir, "certs", "client.key"),
	)
	s.Require().NoError(err)

	s.forward = s.newForwarder()
}

func (s *testingSuite) TearDownSuite() {
	if s.forward != nil {
		s.forward.close()
	}
	s.BaseTestingSuite.TearDownSuite()
}

// BeforeTest waits until both listeners serve their own hostname, so that every test starts from a
// programmed Gateway whatever the test before it removed and restored.
func (s *testingSuite) BeforeTest(suiteName, testName string) {
	s.BaseTestingSuite.BeforeTest(suiteName, testName)
	s.eventuallyServed(s.newClient(s.forward, adminHost, true, true), adminHost, adminCertCN)
	s.eventuallyServed(s.newClient(s.forward, siteHost, false, true), siteHost, wildcardCertCN)
}

// TestClientCertificateRequired checks the baseline: the admin listener answers its hostname only to a
// client with a certificate (BeforeTest checks that it does answer one, and that the wildcard listener
// answers its own hostname without one).
func (s *testingSuite) TestClientCertificateRequired() {
	r := s.getRefusable(adminHost, false, adminHost)
	s.Require().True(r.refused(), "the gateway must refuse a connection for %s without a client certificate, got %s", adminHost, r)
}

// TestReusedConnection sends a request for the admin hostname on a connection that SNI gave to the
// wildcard listener, after a request for the wildcard listener's own hostname on the same connection,
// the way a client reuses a connection for any name the certificate covers. The wildcard listener's
// certificate covers admin.example.com and the admin route is attached to it too, so without isolation
// that request would reach the admin backend without a client certificate. It must get 421 Misdirected
// Request instead.
func (s *testingSuite) TestReusedConnection() {
	for _, tc := range []struct {
		name     string
		http2    bool
		protocol string
	}{
		{name: "HTTP/2", http2: true, protocol: "HTTP/2.0"},
		{name: "HTTP/1.1", http2: false, protocol: "HTTP/1.1"},
	} {
		s.Run(tc.name, func() {
			c := s.newClient(s.forward, siteHost, false, tc.http2)
			defer c.close()

			first := c.get(s.Ctx, siteHost)
			s.Require().Equal(http.StatusOK, first.status, "%s on a connection for %s: %s", siteHost, siteHost, first)
			s.Require().Equal(tc.protocol, first.protocol)
			s.Require().Equal(wildcardCertCN, first.serverCert)

			second := c.get(s.Ctx, adminHost)
			s.Require().Equal(http.StatusMisdirectedRequest, second.status,
				"%s on the connection opened for %s: %s", adminHost, siteHost, second)
			s.Require().Equal(tc.protocol, second.protocol)
			s.Require().EqualValues(1, c.dials.Load(), "both requests must use one connection")
		})
	}
}

// TestServerCertificateRemoval deletes the admin listener's server certificate. The admin listener
// can no longer be programmed, and its hostname must not fall back to the wildcard listener, whose
// certificate covers it: connections for it are closed until the certificate is back.
func (s *testingSuite) TestServerCertificateRemoval() {
	s.assertFailsClosedDuringRemoval(adminCertManifest)
}

// TestClientCARemoval deletes the CA the admin listener validates client certificates with. The admin
// listener can no longer be programmed, and must neither keep serving without client certificate
// validation nor hand its hostname to the wildcard listener: connections for it are closed until the
// CA is back.
func (s *testingSuite) TestClientCARemoval() {
	s.assertFailsClosedDuringRemoval(clientCAManifest)
}

// assertFailsClosedDuringRemoval deletes manifest, which the admin listener needs to be programmed,
// and probes the gateway every probeInterval from before the deletion until Envoy has applied it:
//   - a new connection with SNI admin.example.com and no client certificate, opened from inside the cluster,
//     must never get an HTTP response;
//   - a connection opened for site.example.com before the deletion must answer 421 for
//     admin.example.com, never serve it.
//
// Then it restores manifest and waits until the admin listener serves its hostname again.
func (s *testingSuite) assertFailsClosedDuringRemoval(manifest string) {
	name := filepath.Base(manifest)

	start := time.Now()
	podProbe := s.startPodProbe()
	defer podProbe.stop()
	reused := s.newClient(s.forward, siteHost, false, true)
	defer reused.close()
	reusedProbe := startReusedProbe(s.Ctx, reused)
	defer reusedProbe.stop()

	defer func() {
		s.Require().NoError(s.TestInstallation.ClusterContext.IstioClient.ApplyYAMLFiles("", manifest))
		s.eventuallyListenerProgrammed(metav1.ConditionTrue)
		s.eventuallyServed(s.newClient(s.forward, adminHost, true, true), adminHost, adminCertCN)
		r := s.getRefusable(adminHost, false, adminHost)
		s.Require().True(r.refused(), "the gateway must refuse a connection for %s without a client certificate after %s is restored, got %s", adminHost, name, r)
	}()
	s.Require().NoError(s.TestInstallation.ClusterContext.IstioClient.DeleteYAMLFiles("", manifest))
	s.eventuallyListenerProgrammed(metav1.ConditionFalse)

	// Envoy has applied the removal once it refuses a client with a valid certificate too. A probe
	// that did not reach the gateway says nothing, and is tried again.
	var last result
	converged := false
	for deadline := time.Now().Add(convergenceTimeout); time.Now().Before(deadline); time.Sleep(probeInterval) {
		last = s.getRefusable(adminHost, true, adminHost)
		if last.refused() {
			converged = true
			// Keep probing while Envoy drains the replaced filter chains.
			time.Sleep(3 * time.Second)
			break
		}
	}

	codes := podProbe.stop()
	probed := time.Since(start)
	misdirected, failures := reusedProbe.stop()

	var served []string
	for i, code := range codes {
		if code != "000" {
			served = append(served, fmt.Sprintf("probe %d: HTTP %s", i, code))
		}
	}
	s.T().Logf("%s removed: over %s, %d connections for %s without a client certificate, %d requests for it on a reused %s connection got 421",
		name, probed.Round(100*time.Millisecond), len(codes), adminHost, misdirected, siteHost)
	s.Zero(len(served), "%d of %d connections for %s without a client certificate answered while %s was removed; the first: %v",
		len(served), len(codes), adminHost, name, first(served))
	s.Zero(len(failures), "%d requests for %s on a %s connection answered with other than 421 while %s was removed; the first: %v",
		len(failures), adminHost, siteHost, name, first(failures))
	s.True(converged, "the gateway did not refuse %s with a client certificate within %s of removing %s; the last probe: %s", adminHost, convergenceTimeout, name, last)
	s.Greater(len(codes), 10, "connections for %s probed from the probe pod", adminHost)
	s.Positive(misdirected, "requests for %s on the reused %s connection that got 421", adminHost, siteHost)
}

// first returns the first few of failures, for failure messages.
func first(failures []string) []string {
	return failures[:min(len(failures), 5)]
}

// eventuallyServed waits until c gets 200 for authority, from the listener with the server
// certificate serverCert.
func (s *testingSuite) eventuallyServed(c *client, authority, serverCert string) {
	defer c.close()
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		r := c.get(s.Ctx, authority)
		g.Expect(r.status).To(gomega.Equal(http.StatusOK), "%s: %s", authority, r)
		g.Expect(r.serverCert).To(gomega.Equal(serverCert))
	}, 60*time.Second, 500*time.Millisecond).Should(gomega.Succeed())
}

func (s *testingSuite) eventuallyListenerProgrammed(status metav1.ConditionStatus) {
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		gw := &gwv1.Gateway{}
		g.Expect(s.TestInstallation.ClusterContext.Client.Get(s.Ctx, gatewayName, gw)).To(gomega.Succeed())
		for _, l := range gw.Status.Listeners {
			if l.Name != adminListener {
				continue
			}
			cond := meta.FindStatusCondition(l.Conditions, string(gwv1.ListenerConditionProgrammed))
			g.Expect(cond).NotTo(gomega.BeNil(), "listener %s has no Programmed condition", adminListener)
			g.Expect(cond.Status).To(gomega.Equal(status), "listener %s: %+v", adminListener, l.Conditions)
			return
		}
		g.Expect(gw.Status.Listeners).To(gomega.ContainElement(
			gomega.HaveField("Name", adminListener)), "listener %s in status", adminListener)
	}, 30*time.Second, 200*time.Millisecond).Should(gomega.Succeed())
}

// getOnce sends one HTTP/2 request for authority on a new connection with SNI sni.
func (s *testingSuite) getOnce(fwd *forwarder, sni string, withCert bool, authority string) result {
	c := s.newClient(fwd, sni, withCert, true)
	defer c.close()
	return c.get(s.Ctx, authority)
}

// getRefusable sends one HTTP/2 request for authority on a new connection with SNI sni that the
// gateway may refuse, through a port-forward of its own, which a refusal ends.
func (s *testingSuite) getRefusable(sni string, withCert bool, authority string) result {
	fwd := s.newForwarder()
	defer fwd.close()
	return s.getOnce(fwd, sni, withCert, authority)
}

// errForward marks a request that did not reach the gateway, because its port-forward could not be
// set up or dialed. It says nothing about the gateway.
var errForward = errors.New("port-forward failed")

// result is what one request got. status is 0 when no HTTP response came back: the gateway closed
// the connection or refused the TLS handshake, or the request did not reach it (errForward).
type result struct {
	status     int
	protocol   string
	serverCert string
	err        error
}

// refused reports whether the request reached the gateway and got no HTTP response from it.
func (r result) refused() bool {
	return r.status == 0 && !errors.Is(r.err, errForward)
}

func (r result) String() string {
	if r.status == 0 {
		return fmt.Sprintf("no response (%v)", r.err)
	}
	return fmt.Sprintf("%d over %s from the listener with certificate %q", r.status, r.protocol, r.serverCert)
}

// client sends requests to the gateway through a port-forward on connections it opens with one SNI.
// Requests for another authority reuse the connection, as an HTTP client does when the server
// certificate covers that authority.
type client struct {
	sni       string
	transport *http.Transport
	http      *http.Client
	dials     atomic.Int32
}

// newClient returns a client whose connections go through fwd, send SNI sni and the client
// certificate when withCert is set, and negotiate HTTP/2 when http2 is set, HTTP/1.1 otherwise.
func (s *testingSuite) newClient(fwd *forwarder, sni string, withCert, http2 bool) *client {
	c := &client{sni: sni}
	tlsConfig := &tls.Config{
		ServerName: sni,
		RootCAs:    s.roots,
		MinVersion: tls.VersionTLS12,
	}
	if withCert {
		tlsConfig.Certificates = []tls.Certificate{s.clientCert}
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!http2)
	protocols.SetHTTP2(http2)
	c.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c.dials.Add(1)
			return fwd.dial(ctx)
		},
		TLSClientConfig:     tlsConfig,
		TLSHandshakeTimeout: requestTimeout,
		Protocols:           protocols,
	}
	c.http = &http.Client{Transport: c.transport, Timeout: requestTimeout}
	return c
}

// get sends GET / with authority on the client's connection, opening one first if needed.
func (c *client) get(ctx context.Context, authority string) result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.sni+"/", nil)
	if err != nil {
		return result{err: err}
	}
	// The URL host keys the connection pool, so every request of the client shares its connection,
	// while Host sets the authority of the request.
	req.Host = authority
	resp, err := c.http.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	r := result{status: resp.StatusCode, protocol: resp.Proto}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		r.serverCert = resp.TLS.PeerCertificates[0].Subject.CommonName
	}
	return r
}

func (c *client) close() {
	c.transport.CloseIdleConnections()
}

// reusedProbe sends a request for adminHost every probeInterval on a client whose connection SNI gave
// to the wildcard listener, and records every answer other than 421.
type reusedProbe struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.Mutex
	misdirected int
	failures    []string
}

func startReusedProbe(ctx context.Context, reused *client) *reusedProbe {
	ctx, cancel := context.WithCancel(ctx)
	p := &reusedProbe{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		for {
			r := reused.get(ctx, adminHost)
			if ctx.Err() != nil {
				return
			}
			p.mu.Lock()
			switch r.status {
			case http.StatusMisdirectedRequest:
				p.misdirected++
			case 0:
				// Envoy may close the connection when it replaces the filter chains; the next request
				// opens a new one.
			default:
				p.failures = append(p.failures, fmt.Sprintf("%s: %s", time.Now().Format("15:04:05.000"), r))
			}
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(probeInterval):
			}
		}
	}()
	return p
}

// stop ends the probe, and returns how many requests got 421 and the answers other than 421.
func (p *reusedProbe) stop() (int, []string) {
	p.cancel()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.misdirected, append([]string(nil), p.failures...)
}

// podProbe opens connections with SNI adminHost and no client certificate from the probe pod, in
// podProbeLoops loops that each pause probeInterval between two connections, until stopped.
type podProbe struct {
	s       *testingSuite
	id      string
	done    chan struct{}
	stopped bool
}

func (s *testingSuite) startPodProbe() *podProbe {
	p := &podProbe{s: s, id: fmt.Sprintf("/tmp/listener-isolation-%d", time.Now().UnixNano()), done: make(chan struct{})}
	// The ClusterIP rather than the Service name keeps DNS lookups out of the loop.
	svc := &corev1.Service{}
	s.Require().NoError(s.TestInstallation.ClusterContext.Client.Get(s.Ctx, gatewayName, svc))
	gateway := svc.Spec.ClusterIP
	// curl prints 000 as the status when no HTTP response came back.
	// Several loops, because starting curl can take longer than probeInterval, for example when the
	// image runs emulated.
	script := fmt.Sprintf(`probe() {
  while [ ! -e %[1]s.stop ]; do
    curl -sk -o /dev/null --max-time 2 -w '%%{http_code}\n' --connect-to %[2]s:%[3]d:%[4]s:%[3]d https://%[2]s:%[3]d/ >>%[1]s.log
    sleep %[5]g
  done
}
for i in $(seq %[6]d); do probe & done
wait`, p.id, adminHost, gatewayPort, gateway, probeInterval.Seconds(), podProbeLoops)
	go func() {
		defer close(p.done)
		_, _, _ = p.exec(context.Background(), script)
	}()
	// Wait for the first probe, so that the probes cover what follows.
	s.TestInstallation.AssertionsT(s.T()).Gomega.Eventually(func(g gomega.Gomega) {
		_, _, err := p.exec(s.Ctx, fmt.Sprintf("test -s %s.log", p.id))
		g.Expect(err).NotTo(gomega.HaveOccurred())
	}, 30*time.Second, 200*time.Millisecond).Should(gomega.Succeed())
	return p
}

// stop ends the probe and returns the status of each probe, 000 for no response. It returns nil when
// called again.
func (p *podProbe) stop() []string {
	if p.stopped {
		return nil
	}
	p.stopped = true
	_, _, err := p.exec(context.Background(), fmt.Sprintf("touch %s.stop", p.id))
	p.s.Require().NoError(err)
	<-p.done
	out, _, err := p.exec(p.s.Ctx, fmt.Sprintf("cat %[1]s.log && rm -f %[1]s.log %[1]s.stop", p.id))
	p.s.Require().NoError(err)
	return strings.Fields(out)
}

func (p *podProbe) exec(ctx context.Context, script string) (string, string, error) {
	return p.s.TestInstallation.ClusterContext.Cli.Execute(ctx, "exec", "-n", "default", "listener-isolation-probe",
		"-c", "curl", "--", "sh", "-c", script)
}

// forwarder port-forwards to a port of the Gateway's Service, and reopens the forward after it
// breaks, for example because the gateway reset one of its connections.
type forwarder struct {
	kubeContext string
	service     types.NamespacedName
	port        int

	mu  sync.Mutex
	fwd portforward.PortForwarder
}

func (s *testingSuite) newForwarder() *forwarder {
	return &forwarder{
		kubeContext: s.TestInstallation.ClusterContext.KubeContext,
		service:     gatewayName,
		port:        gatewayPort,
	}
}

func (f *forwarder) dial(ctx context.Context) (net.Conn, error) {
	fwd, err := f.get(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errForward, err)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", fwd.Address())
	if err != nil {
		f.drop(fwd)
		return nil, fmt.Errorf("%w: %w", errForward, err)
	}
	return conn, nil
}

func (f *forwarder) get(ctx context.Context) (portforward.PortForwarder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fwd != nil {
		return f.fwd, nil
	}
	fwd := portforward.NewApiPortForwarder(
		portforward.WithKubeContext(f.kubeContext),
		portforward.WithService(f.service.Name, f.service.Namespace),
		portforward.WithRemotePort(f.port),
	)
	if err := fwd.Start(ctx); err != nil {
		return nil, fmt.Errorf("port-forward to service %s port %d: %w", f.service, f.port, err)
	}
	f.fwd = fwd
	return fwd, nil
}

func (f *forwarder) drop(fwd portforward.PortForwarder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fwd == fwd {
		f.fwd.Close()
		f.fwd = nil
	}
}

func (f *forwarder) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fwd != nil {
		f.fwd.Close()
		f.fwd = nil
	}
}
