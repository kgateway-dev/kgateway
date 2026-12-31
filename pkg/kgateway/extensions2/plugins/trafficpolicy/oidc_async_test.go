package trafficpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/apiclient"
	apifake "github.com/kgateway-dev/kgateway/v2/pkg/apiclient/fake"
	k8splugin "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/kubernetes"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// silentHost is a host that accepts TCP connections and never answers, so a discovery against
// it waits for a TLS ServerHello until its context expires. It is the cheapest way for whoever
// writes a GatewayExtension to hold a discovery open, and any number of distinct issuer URIs
// can name it by varying the path.
type silentHost struct {
	addr  string
	mu    sync.Mutex
	spans []*connSpan
}

// connSpan is how long the host saw one connection open. closed is zero while it still is.
type connSpan struct {
	opened, closed time.Time
}

// connTeardownGrace is how much of the end of a closed connection peakConnections ignores. A
// discovery that times out frees its slot at once, while its connection is closed by another
// goroutine and the host learns of that later still, so the next discovery's connection can
// arrive first. It must stay below the shortest discovery timeout used with a silentHost,
// so that discoveries which really overlap are still counted.
const connTeardownGrace = 150 * time.Millisecond

func newSilentHost(t *testing.T) *silentHost {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	h := &silentHost{addr: listener.Addr().String()}
	var conns []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			span := &connSpan{opened: time.Now()}
			h.mu.Lock()
			h.spans = append(h.spans, span)
			conns = append(conns, conn)
			h.mu.Unlock()
			go func() {
				// Drain until the client gives up and closes its end: the first read returns
				// as soon as its ClientHello arrives, while it still holds the connection.
				buf := make([]byte, 1<<16)
				for {
					if _, err := conn.Read(buf); err != nil {
						break
					}
				}
				h.mu.Lock()
				span.closed = time.Now()
				h.mu.Unlock()
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	return h
}

func (h *silentHost) issuer(i int) string {
	return fmt.Sprintf("https://%s/issuer-%d", h.addr, i)
}

// peakConnections is the most connections the host has held open at once, not counting the
// last connTeardownGrace of those that have closed.
func (h *silentHost) peakConnections() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	peak := 0
	// The count only rises when a connection opens, so the peak is at one of those moments.
	for _, at := range h.spans {
		open := 0
		for _, span := range h.spans {
			if span.opened.After(at.opened) {
				continue
			}
			if span.closed.IsZero() || span == at || span.closed.Add(-connTeardownGrace).After(at.opened) {
				open++
			}
		}
		peak = max(peak, open)
	}
	return peak
}

// requirePeakConnections asserts the host never held more than limit connections open at once.
// It allows a moment for the host to record that connections which just expired have closed,
// since until then they count as open. Connections that overlapped for longer than
// connTeardownGrace still count once closed, and one that outlives its discovery stays open for
// longer than this waits.
func (h *silentHost) requirePeakConnections(t *testing.T, limit int, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	peak := h.peakConnections()
	for peak > limit && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		peak = h.peakConnections()
	}
	require.LessOrEqual(t, peak, limit, msg)
}

func newHealthyIssuer(t *testing.T, tokenEndpoint string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         tokenEndpoint,
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// gatedIssuer is an issuer whose n-th discovery request (from 0) is answered only once
// release(n) is called.
type gatedIssuer struct {
	*httptest.Server
	mu       sync.Mutex
	gates    map[int]chan struct{}
	requests atomic.Int64
}

func newGatedIssuer(t *testing.T, tokenEndpoint string) *gatedIssuer {
	t.Helper()
	g := &gatedIssuer{gates: map[int]chan struct{}{}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		<-g.gate(int(g.requests.Add(1) - 1))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         tokenEndpoint,
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	t.Cleanup(g.Close)
	// Runs first: Close waits for the handlers, so release any still held.
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for n, gate := range g.gates {
			select {
			case <-gate:
			default:
				close(g.gates[n])
			}
		}
	})
	return g
}

func (g *gatedIssuer) gate(n int) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gates[n] == nil {
		g.gates[n] = make(chan struct{})
	}
	return g.gates[n]
}

func (g *gatedIssuer) release(n int) {
	close(g.gate(n))
}

func extSource(namespace string, i int) ir.ObjectSource {
	return ir.ObjectSource{Namespace: namespace, Name: fmt.Sprintf("ext-%d", i)}
}

// oidcHarness is a GatewayExtension collection built from the real collections, with the
// discoverer wired in as TranslateGatewayExtensionBuilder wires it.
type oidcHarness struct {
	client     apiclient.Client
	discoverer *oidcProviderConfigDiscoverer
	extensions krt.Collection[TrafficPolicyGatewayExtensionIR]
}

func oauth2Extension(namespace, name, issuer string) *kgateway.GatewayExtension {
	return &kgateway.GatewayExtension{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: kgateway.GatewayExtensionSpec{
			OAuth2: &kgateway.OAuth2Provider{
				IssuerURI:  new(issuer),
				LogoutPath: "/logout",
				BackendRef: gwv1.BackendRef{
					BackendObjectReference: gwv1.BackendObjectReference{
						Kind: new(gwv1.Kind("Service")),
						Name: "idp",
						Port: new(gwv1.PortNumber(80)),
					},
				},
				Credentials: kgateway.OAuth2Credentials{
					ClientID:        "kgateway",
					ClientSecretRef: corev1.LocalObjectReference{Name: "idp-client-secret"},
				},
			},
		},
	}
}

// oauth2Namespace returns the Service and Secret an extension from oauth2Extension needs in
// namespace.
func oauth2Namespace(namespace string) []client.Object {
	return []client.Object{
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "idp", Namespace: namespace},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "idp-client-secret", Namespace: namespace},
			Data:       map[string][]byte{clientSecretKey: []byte("shhh")},
		},
	}
}

func newOIDCHarness(t *testing.T, configure func(*oidcProviderConfigDiscoverer), objects ...client.Object) *oidcHarness {
	t.Helper()
	ctx := t.Context()

	objs := []client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      wellknown.OAuth2HMACSecret.Name,
				Namespace: wellknown.OAuth2HMACSecret.Namespace,
			},
			Data: map[string][]byte{wellknown.OAuth2HMACSecretKey: []byte("hmac")},
		},
	}
	objs = append(objs, objects...)
	fakeClient := apifake.NewClient(t, objs...)

	settings := apisettings.Settings{}
	commoncol, err := collections.NewCommonCollections(
		ctx, krtutil.NewKrtOptions(ctx.Done(), nil), fakeClient, wellknown.DefaultGatewayControllerName, settings,
	)
	require.NoError(t, err)

	// Built and started before InitPlugins, as the plugin is in production: BackendIndex is
	// only set by InitPlugins.
	discoverer := newOIDCProviderConfigDiscoverer(newOIDCDiscoveryTargets(commoncol))
	discoverer.cacheRefreshInterval = time.Hour
	discoverer.failureRetryInterval = time.Hour
	if configure != nil {
		configure(discoverer)
	}
	go discoverer.run(ctx)
	commoncol.InitPlugins(ctx, k8splugin.NewPlugin(ctx, commoncol), settings)

	extensions := krt.NewCollection(commoncol.GatewayExtensions, gatewayExtensionBuilder(commoncol, discoverer))
	fakeClient.RunAndWait(ctx.Done())
	return &oidcHarness{client: fakeClient, discoverer: discoverer, extensions: extensions}
}

func (h *oidcHarness) get(namespace, name string) *TrafficPolicyGatewayExtensionIR {
	return h.extensions.GetKey(krt.Named{Name: name, Namespace: namespace}.ResourceName())
}

func tokenEndpointOf(out *TrafficPolicyGatewayExtensionIR) string {
	if out == nil || out.OAuth2 == nil {
		return ""
	}
	return out.OAuth2.cfg.GetConfig().GetTokenEndpoint().GetUri()
}

// TestOIDCStartupPublishesDiscoveredConfig asserts a controller starting with OAuth2 extensions
// already present publishes their discovered configs in the collection's first state, rather
// than a pending error a re-translation fixes up moments later, and that a namespace naming
// silent issuers delays that state by at most one budget.
func TestOIDCStartupPublishesDiscoveredConfig(t *testing.T) {
	healthy, _ := newHealthyIssuer(t, "https://idp.example.com/token")
	host := newSilentHost(t)

	objects := append(oauth2Namespace("platform"), oauth2Extension("platform", "sso", healthy.URL))
	objects = append(objects, oauth2Namespace("tenant")...)
	for i := range 5 {
		objects = append(objects, oauth2Extension("tenant", fmt.Sprintf("idp-%d", i), host.issuer(i)))
	}
	const budget = time.Second
	start := time.Now()
	h := newOIDCHarness(t, func(o *oidcProviderConfigDiscoverer) { o.firstDiscoveryTimeout = budget }, objects...)

	var mu sync.Mutex
	var first *TrafficPolicyGatewayExtensionIR
	h.extensions.Register(func(ev krt.Event[TrafficPolicyGatewayExtensionIR]) {
		mu.Lock()
		defer mu.Unlock()
		if first == nil && ev.New != nil && ev.New.Name == "platform/sso" {
			first = ev.New
		}
	})
	require.Eventually(t, h.extensions.HasSynced, 10*time.Second, 10*time.Millisecond, "extensions should sync")
	require.Less(t, time.Since(start), 5*budget, "five silent issuers should cost one budget, not five")

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, first)
	require.NoError(t, first.Err, "the first published state should carry the discovered config")
	require.Equal(t, "https://idp.example.com/token", tokenEndpointOf(first))
}

// TestOIDCTurnedAwayDiscoveryIsRetried asserts an extension whose discovery found no free slot
// is discovered, and re-translated, once a slot frees up, with no Kubernetes object changing.
func TestOIDCTurnedAwayDiscoveryIsRetried(t *testing.T) {
	healthy, _ := newHealthyIssuer(t, "https://idp.example.com/token")
	host := newSilentHost(t)

	objects := append(oauth2Namespace("default"),
		oauth2Extension("default", "silent", host.issuer(0)),
		oauth2Extension("default", "sso", healthy.URL),
	)
	h := newOIDCHarness(t, func(o *oidcProviderConfigDiscoverer) {
		o.maxInFlightPerNamespace = 1
		o.firstDiscoveryTimeout = 300 * time.Millisecond
	}, objects...)

	require.Eventually(t, func() bool {
		silent := h.get("default", "silent")
		return tokenEndpointOf(h.get("default", "sso")) == "https://idp.example.com/token" &&
			silent != nil && silent.Err != nil && !errors.Is(silent.Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond, "both extensions should settle without any object changing")
	host.requirePeakConnections(t, 1, "the namespace has a single slot")
}

// TestOIDCDiscoveryDoesNotBlockTranslation asserts a namespace naming many issuers on a host that
// never answers holds up neither another namespace's new extension nor its own translation: the
// GatewayExtension transform only reads discovered configs, so it never waits on the network.
func TestOIDCDiscoveryDoesNotBlockTranslation(t *testing.T) {
	r := require.New(t)
	ctx := t.Context()

	host := newSilentHost(t)
	healthy, _ := newHealthyIssuer(t, "https://victim.example.com/token")
	objects := append(oauth2Namespace("tenant"), oauth2Namespace("victim")...)
	h := newOIDCHarness(t, nil, objects...)
	require.Eventually(t, h.extensions.HasSynced, 10*time.Second, 10*time.Millisecond)

	tenant := h.client.Kgateway().GatewayKgateway().GatewayExtensions("tenant")
	for i := range 10 {
		_, err := tenant.Create(ctx, oauth2Extension("tenant", fmt.Sprintf("idp-%d", i), host.issuer(i)), metav1.CreateOptions{})
		r.NoError(err)
	}
	start := time.Now()
	_, err := h.client.Kgateway().GatewayKgateway().GatewayExtensions("victim").
		Create(ctx, oauth2Extension("victim", "sso", healthy.URL), metav1.CreateOptions{})
	r.NoError(err)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("victim", "sso")) == "https://victim.example.com/token"
	}, 5*time.Second, 10*time.Millisecond, "the other namespace's extension should not wait behind the silent issuers")
	r.Less(time.Since(start), 2*time.Second)

	for i := range 10 {
		out := h.get("tenant", fmt.Sprintf("idp-%d", i))
		r.NotNil(out, "every tenant extension should have been translated")
		r.ErrorIs(out.Err, errOIDCDiscoveryPending)
		r.ErrorContains(out.Err, host.issuer(i)+wellKnownOpenIDConfPath, "the error should name the discovery URL")
	}
}

// TestOIDCDiscoveryBoundsConcurrentDiscoveries asserts one namespace naming many silent issuers
// holds at most its share of discovery slots open, is told why the rest wait, and cannot take the
// slots another namespace needs; and that the issuers it queued are still discovered as slots
// free up.
func TestOIDCDiscoveryBoundsConcurrentDiscoveries(t *testing.T) {
	r := require.New(t)

	host := newSilentHost(t)
	healthy, _ := newHealthyIssuer(t, "https://victim.example.com/token")
	o := newTestDiscoverer(t)
	o.maxInFlight = 3
	o.maxInFlightPerNamespace = 2
	o.firstDiscoveryTimeout = 300 * time.Millisecond

	const tenantIssuers = 6
	for i := range tenantIssuers {
		o.setTarget(extSource("tenant", i), host.issuer(i), nil)
	}
	require.Eventually(t, func() bool {
		state := o.stateOf(extSource("tenant", tenantIssuers-1))
		return state != nil && errors.Is(state.err, errOIDCDiscoveryPending)
	}, 5*time.Second, 5*time.Millisecond)
	r.ErrorContains(o.stateOf(extSource("tenant", tenantIssuers-1)).err,
		"waiting for a free slot, 2 discoveries already in progress for namespace tenant",
		"a queued issuer should say which namespace's discoveries it waits behind")
	o.mu.Lock()
	r.Equal(2, o.inFlightByNamespace["tenant"])
	o.mu.Unlock()

	// Another namespace still gets a slot, and completes while the tenant's are all pending.
	cfg, err := discoverSync(t, o, extSource("victim", 0), healthy.URL, nil)
	r.NoError(err)
	r.Equal("https://victim.example.com/token", cfg.TokenEndpoint)

	// Each tenant issuer is eventually discovered, two at a time, with nothing re-translating.
	for i := range tenantIssuers {
		_, err := discoverSync(t, o, extSource("tenant", i), host.issuer(i), nil)
		r.Error(err)
		r.NotErrorIs(err, errOIDCDiscoveryPending)
	}
	waitIdle(t, o)
	host.requirePeakConnections(t, o.maxInFlightPerNamespace,
		"the tenant should never hold more connections open than its namespace's slots")
	o.mu.Lock()
	r.Empty(o.inFlightByNamespace)
	r.Empty(o.waiting)
	o.mu.Unlock()
}

// TestOIDCDiscoveryGlobalBound asserts the slots across namespaces are bounded too.
func TestOIDCDiscoveryGlobalBound(t *testing.T) {
	r := require.New(t)

	host := newSilentHost(t)
	o := newTestDiscoverer(t)
	o.maxInFlight = 3
	o.maxInFlightPerNamespace = 2

	for i := range 6 {
		o.setTarget(extSource(fmt.Sprintf("ns-%d", i), i), host.issuer(i), nil)
	}
	require.Eventually(t, func() bool {
		state := o.stateOf(extSource("ns-5", 5))
		return state != nil && errors.Is(state.err, errOIDCDiscoveryPending)
	}, 5*time.Second, 5*time.Millisecond)
	r.ErrorContains(o.stateOf(extSource("ns-5", 5)).err, "waiting for a free slot, 3 discoveries already in progress")
	o.mu.Lock()
	r.Equal(3, o.inFlight)
	o.mu.Unlock()
}

// TestOIDCDiscoveryDropsPrunedFirstDiscovery asserts a first discovery whose entry nothing reads
// any more is cancelled, freeing its slot and connection, and that its outcome neither resurrects
// the entry nor completes a newer discovery of it started after the drop.
func TestOIDCDiscoveryDropsPrunedFirstDiscovery(t *testing.T) {
	r := require.New(t)

	server := newGatedIssuer(t, "https://example.com/token")
	issuer := server.URL
	key := testKey(issuer, nil)
	o := newTestDiscoverer(t)

	o.setTarget(testExtensionSource, issuer, nil)
	require.Eventually(t, func() bool { return server.requests.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	first, _ := o.load(key)

	// The extension goes away while its discovery is in flight.
	o.dropTarget(testExtensionSource)
	require.Eventually(t, func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.inFlight == 0 && len(o.entries) == 0
	}, 5*time.Second, 5*time.Millisecond, "the dropped entry's discovery should be cancelled")
	r.Nil(o.stateOf(testExtensionSource))
	r.False(o.hasClient(key.tlsDigest), "a cancelled discovery should not keep its entry's client alive")

	// Dropped and re-created in one batch this time, so the first discovery is still running,
	// cancelled, when the second one starts. Its late end must not touch the second one.
	o.setTarget(testExtensionSource, issuer, nil)
	require.Eventually(t, func() bool { return server.requests.Load() == 2 }, 5*time.Second, 5*time.Millisecond)
	stale, _ := o.load(key)
	target := *o.targets.GetKey(testExtensionSource.ResourceName())
	o.onTargets(o.ctx, []krt.Event[discoveryTarget]{
		{Old: &target, Event: controllers.EventDelete},
		{New: &target, Event: controllers.EventAdd},
	})
	fresh, _ := o.load(key)
	r.NotSame(stale.flight, fresh.flight)
	r.NotSame(first.flight, fresh.flight)
	require.Eventually(t, func() bool { return server.requests.Load() == 3 }, 5*time.Second, 5*time.Millisecond)
	server.release(0)
	server.release(1)
	require.Eventually(t, func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.inFlight == 1
	}, 5*time.Second, 5*time.Millisecond, "the cancelled discoveries should end")
	current, _ := o.load(key)
	r.Same(fresh.flight, current.flight, "a dropped discovery should not release the entry's newer discovery")
	state := o.stateOf(testExtensionSource)
	r.NotNil(state)
	r.ErrorIs(state.err, errOIDCDiscoveryPending, "a dropped discovery should not settle the entry's newer discovery")

	server.release(2)
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.Equal("https://example.com/token", cfg.TokenEndpoint)
}

// TestOIDCDiscoveryDropsPrunedRefresh is the same for a refresh in flight.
func TestOIDCDiscoveryDropsPrunedRefresh(t *testing.T) {
	r := require.New(t)

	server := newGatedIssuer(t, "https://example.com/token")
	issuer := server.URL
	key := testKey(issuer, nil)
	o := newTestDiscoverer(t)

	server.release(0)
	_, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)

	o.expire(key)
	o.refreshOnce()
	require.Eventually(t, func() bool { return server.requests.Load() == 2 }, 5*time.Second, 5*time.Millisecond)
	o.dropTarget(testExtensionSource)
	// The drop reaches the discoverer asynchronously. Answer the refresh only once the entry is
	// gone, so the refresh is in flight when it is dropped.
	require.Eventually(t, func() bool {
		_, cached := o.load(key)
		return !cached
	}, 5*time.Second, 5*time.Millisecond, "the dropped entry should be removed")
	server.release(1)
	waitIdle(t, o)

	_, cached := o.load(key)
	r.False(cached, "a refresh of a dropped entry should not resurrect it")
	r.Nil(o.stateOf(testExtensionSource))
}

// TestOIDCRefreshDoesNotWaitOnSlowIssuers asserts a refresh pass returns without waiting for
// the discoveries it starts, so one namespace's silent issuers delay neither the next pass nor
// another namespace's refreshes.
func TestOIDCRefreshDoesNotWaitOnSlowIssuers(t *testing.T) {
	r := require.New(t)

	host := newSilentHost(t)
	healthy, requests := newHealthyIssuer(t, "https://victim.example.com/token")
	o := newTestDiscoverer(t)
	o.firstDiscoveryTimeout = 200 * time.Millisecond

	var keys []discoveryKey
	for i := range 2 {
		_, err := discoverSync(t, o, extSource("tenant", i), host.issuer(i), nil)
		r.Error(err)
		keys = append(keys, testKey(host.issuer(i), nil))
	}
	_, err := discoverSync(t, o, extSource("victim", 0), healthy.URL, nil)
	r.NoError(err)
	healthyKey := testKey(healthy.URL, nil)
	keys = append(keys, healthyKey)
	r.Equal(int64(1), requests.Load())
	peakBefore := host.peakConnections()

	for pass := range 3 {
		o.expire(keys...)
		start := time.Now()
		o.refreshOnce()
		r.Less(time.Since(start), 100*time.Millisecond, "a refresh pass should not wait on its discoveries")
		require.Eventually(t, func() bool { return requests.Load() == int64(2+pass) }, 5*time.Second, 5*time.Millisecond,
			"the healthy issuer should be refreshed on every pass while the silent ones are in flight")
		// The request arrives before its discovery ends; a pass started meanwhile would skip it.
		require.Eventually(t, func() bool {
			e, _ := o.load(healthyKey)
			return e.flight == nil
		}, 5*time.Second, 5*time.Millisecond, "the healthy issuer's refresh should complete")
	}
	host.requirePeakConnections(t, max(peakBefore, 2),
		"an issuer whose refresh is still in flight should not be refreshed again")
}

// TestOIDCDiscovererWarmUpIsBoundedAcrossIssuers asserts the warm-up, which holds back the
// translation of every extension relying on discovery, spends at most one budget for all of the
// initial issuers together, and that a namespace naming many silent issuers cannot keep another
// namespace's issuer from being warmed.
func TestOIDCDiscovererWarmUpIsBoundedAcrossIssuers(t *testing.T) {
	r := require.New(t)

	host := newSilentHost(t)
	healthy, _ := newHealthyIssuer(t, "https://victim.example.com/token")
	targets := krt.NewMutableCollection[discoveryTarget](nil, nil)
	o := newOIDCProviderConfigDiscoverer(targets.AsCollection())
	o.firstDiscoveryTimeout = 500 * time.Millisecond
	o.maxInFlight = 3
	o.maxInFlightPerNamespace = 2

	// The tenant's issuers come first.
	for i := range 6 {
		targets.UpdateObject(testTarget(extSource("tenant", i), host.issuer(i), nil))
	}
	victim := extSource("victim", 0).ResourceName()
	targets.UpdateObject(testTarget(extSource("victim", 0), healthy.URL, nil))

	start := time.Now()
	r.True(o.start(t.Context()))
	r.Less(time.Since(start), 2*o.firstDiscoveryTimeout, "warm-up should spend one budget for all issuers, not one per issuer")
	r.True(o.states.HasSynced())

	state := o.states.GetKey(victim)
	r.NotNil(state)
	r.NoError(state.err, "the other namespace's issuer should be discovered before the first translation")
	r.Equal("https://victim.example.com/token", state.cfg.TokenEndpoint)
	host.requirePeakConnections(t, 2, "the tenant should never hold more connections open than its namespace's slots")
}

// pendingEditHarness serves the extension default/sso from oldIssuer, and records every config it
// is translated to from then on.
type pendingEditHarness struct {
	*oidcHarness
	mu   sync.Mutex
	seen []*TrafficPolicyGatewayExtensionIR
}

func newPendingEditHarness(t *testing.T, oldIssuer string) *pendingEditHarness {
	t.Helper()
	h := &pendingEditHarness{oidcHarness: newOIDCHarness(t, nil, append(oauth2Namespace("default"), oauth2Extension("default", "sso", oldIssuer))...)}
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out != nil && (out.Err != nil || out.OAuth2 != nil)
	}, 10*time.Second, 10*time.Millisecond, "extension should be translated")
	h.extensions.Register(func(ev krt.Event[TrafficPolicyGatewayExtensionIR]) {
		if ev.New != nil && ev.New.Name == "default/sso" {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.seen = append(h.seen, ev.New)
		}
	})
	return h
}

// edit applies change to default/sso.
func (h *pendingEditHarness) edit(t *testing.T, change func(*kgateway.OAuth2Provider)) {
	t.Helper()
	gatewayExtensions := h.client.Kgateway().GatewayKgateway().GatewayExtensions("default")
	current, err := gatewayExtensions.Get(t.Context(), "sso", metav1.GetOptions{})
	require.NoError(t, err)
	change(current.Spec.OAuth2)
	_, err = gatewayExtensions.Update(t.Context(), current, metav1.UpdateOptions{})
	require.NoError(t, err)
}

// waitPending waits until the discoverer reports default/sso pending on issuer.
func (h *pendingEditHarness) waitPending(t *testing.T, issuer string) {
	t.Helper()
	extName := ir.ObjectSource{
		Group: wellknown.GatewayExtensionGVK.Group, Kind: wellknown.GatewayExtensionGVK.Kind,
		Namespace: "default", Name: "sso",
	}.ResourceName()
	require.Eventually(t, func() bool {
		h.discoverer.mu.Lock()
		defer h.discoverer.mu.Unlock()
		e := h.discoverer.entries[testKey(issuer, nil)]
		if e == nil {
			return false
		}
		_, reads := e.exts[extName]
		return reads && !e.settled() && e.flight != nil
	}, 10*time.Second, 10*time.Millisecond, "the new issuer should be pending")
}

func clientIDOf(out *TrafficPolicyGatewayExtensionIR) string {
	if out == nil || out.OAuth2 == nil {
		return ""
	}
	return out.OAuth2.cfg.GetConfig().GetCredentials().GetClientId()
}

// TestOIDCIssuerEditReportsNewIssuerPending asserts re-pointing an extension at another issuer
// reports that issuer pending until its discovery completes, and never builds the extension from
// the previous issuer's document meanwhile.
func TestOIDCIssuerEditReportsNewIssuerPending(t *testing.T) {
	r := require.New(t)

	oldIssuer, _ := newHealthyIssuer(t, "https://old.example.com/token")
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")
	h := newPendingEditHarness(t, oldIssuer.URL)
	r.Equal("https://old.example.com/token", tokenEndpointOf(h.get("default", "sso")))

	h.edit(t, func(p *kgateway.OAuth2Provider) { p.IssuerURI = new(newIssuer.URL) })
	h.waitPending(t, newIssuer.URL)
	require.Eventually(t, func() bool {
		return errors.Is(h.get("default", "sso").Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond, "the new issuer should be reported pending")
	r.ErrorContains(h.get("default", "sso").Err, newIssuer.URL+wellKnownOpenIDConfPath)

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "sso")) == "https://new.example.com/token"
	}, 10*time.Second, 10*time.Millisecond, "the completed discovery should re-translate the extension")

	h.mu.Lock()
	defer h.mu.Unlock()
	for i, out := range h.seen {
		if i > 0 && tokenEndpointOf(out) == "https://old.example.com/token" {
			r.Fail("the extension should not be built from the previous issuer's document after the edit")
		}
	}
}

// TestOIDCProviderMigrationNeverMixesProviders asserts an edit that changes the issuer together
// with anything else, as migrating to another provider does, reports the new issuer pending
// rather than pairing the previous provider's endpoints with the new settings.
func TestOIDCProviderMigrationNeverMixesProviders(t *testing.T) {
	r := require.New(t)

	oldIssuer, _ := newHealthyIssuer(t, "https://old.example.com/token")
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")
	h := newPendingEditHarness(t, oldIssuer.URL)

	h.edit(t, func(p *kgateway.OAuth2Provider) {
		p.IssuerURI = new(newIssuer.URL)
		p.Credentials.ClientID = "kgateway-v2"
	})
	h.waitPending(t, newIssuer.URL)
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out.Err != nil
	}, 10*time.Second, 10*time.Millisecond, "the new issuer should be reported pending")
	r.ErrorIs(h.get("default", "sso").Err, errOIDCDiscoveryPending)
	r.ErrorContains(h.get("default", "sso").Err, newIssuer.URL+wellKnownOpenIDConfPath)

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return tokenEndpointOf(out) == "https://new.example.com/token" && clientIDOf(out) == "kgateway-v2"
	}, 10*time.Second, 10*time.Millisecond, "the completed discovery should re-translate the extension")

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, out := range h.seen {
		if out.OAuth2 == nil {
			continue
		}
		pair := tokenEndpointOf(out) + " " + clientIDOf(out)
		r.Contains([]string{"https://old.example.com/token kgateway", "https://new.example.com/token kgateway-v2"}, pair,
			"a translation should never mix one provider's endpoints with the other's settings")
	}
}

// TestOIDCIssuerEditAfterFailureReportsNewIssuer asserts an extension that was failing, and is
// re-pointed at another issuer, reports that issuer pending rather than keeping the previous
// issuer's failure, so the TrafficPolicies referencing it name the right issuer.
func TestOIDCIssuerEditAfterFailureReportsNewIssuer(t *testing.T) {
	r := require.New(t)

	broken := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(broken.Close)
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")
	h := newPendingEditHarness(t, broken.URL)
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out.Err != nil && !errors.Is(out.Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond)
	r.ErrorContains(h.get("default", "sso").Err, "unexpected status code 404")

	h.edit(t, func(p *kgateway.OAuth2Provider) { p.IssuerURI = new(newIssuer.URL) })
	h.waitPending(t, newIssuer.URL)
	require.Eventually(t, func() bool {
		return errors.Is(h.get("default", "sso").Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond, "the extension should report the new issuer pending")
	r.ErrorContains(h.get("default", "sso").Err, newIssuer.URL+wellKnownOpenIDConfPath)
	r.NotContains(h.get("default", "sso").Err.Error(), "404")

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "sso")) == "https://new.example.com/token"
	}, 10*time.Second, 10*time.Millisecond)
}

// TestOIDCNewExtensionReportsPending asserts a new extension naming an issuer still being
// discovered has nothing to keep, and gets the pending error.
func TestOIDCNewExtensionReportsPending(t *testing.T) {
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")
	h := newOIDCHarness(t, nil, oauth2Namespace("default")...)
	require.Eventually(t, h.extensions.HasSynced, 10*time.Second, 10*time.Millisecond)
	_, err := h.client.Kgateway().GatewayKgateway().GatewayExtensions("default").
		Create(t.Context(), oauth2Extension("default", "fresh", newIssuer.URL), metav1.CreateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		out := h.get("default", "fresh")
		return out != nil && out.Err != nil
	}, 10*time.Second, 10*time.Millisecond)
	require.ErrorIs(t, h.get("default", "fresh").Err, errOIDCDiscoveryPending)

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "fresh")) == "https://new.example.com/token"
	}, 10*time.Second, 10*time.Millisecond)
}

// TestOIDCExtensionNoLongerDiscoveringReleasesEntry asserts an extension edited to spell out every
// endpoint stops reading its discovered config, and its entry is dropped rather than polled.
func TestOIDCExtensionNoLongerDiscoveringReleasesEntry(t *testing.T) {
	r := require.New(t)
	ctx := t.Context()

	issuer, _ := newHealthyIssuer(t, "https://idp.example.com/token")
	h := newOIDCHarness(t, nil, append(oauth2Namespace("default"), oauth2Extension("default", "sso", issuer.URL))...)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "sso")) == "https://idp.example.com/token"
	}, 10*time.Second, 10*time.Millisecond)

	gatewayExtensions := h.client.Kgateway().GatewayKgateway().GatewayExtensions("default")
	current, err := gatewayExtensions.Get(ctx, "sso", metav1.GetOptions{})
	r.NoError(err)
	explicit := kgateway.HttpsUri("https://explicit.example.com/token")
	current.Spec.OAuth2.TokenEndpoint = &explicit
	current.Spec.OAuth2.AuthorizationEndpoint = &explicit
	current.Spec.OAuth2.EndSessionEndpoint = &explicit
	_, err = gatewayExtensions.Update(ctx, current, metav1.UpdateOptions{})
	r.NoError(err)

	require.Eventually(t, func() bool {
		h.discoverer.mu.Lock()
		defer h.discoverer.mu.Unlock()
		return tokenEndpointOf(h.get("default", "sso")) == "https://explicit.example.com/token" &&
			len(h.discoverer.entries) == 0
	}, 10*time.Second, 10*time.Millisecond, "the entry nothing reads any more should be dropped")
}

// TestOIDCInvalidIssuerURIIsReportedNotDiscovered asserts a malformed issuer URI is reported on
// the extension and never cached: only editing the extension can fix it, so there is nothing to
// retry.
func TestOIDCInvalidIssuerURIIsReportedNotDiscovered(t *testing.T) {
	h := newOIDCHarness(t, nil, append(oauth2Namespace("default"), oauth2Extension("default", "sso", "://invalid-url"))...)
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out != nil && out.Err != nil
	}, 10*time.Second, 10*time.Millisecond)
	require.ErrorContains(t, h.get("default", "sso").Err, "error parsing discovery URL")
	h.discoverer.mu.Lock()
	defer h.discoverer.mu.Unlock()
	require.Empty(t, h.discoverer.entries)
}

// TestOIDCIssuerEditAfterIncompleteDocumentReportsNewIssuer asserts a document that did not build
// a working config, here one without a token endpoint, does not stand in for the new issuer's:
// the extension reports the new issuer pending rather than the previous document's problem.
func TestOIDCIssuerEditAfterIncompleteDocumentReportsNewIssuer(t *testing.T) {
	r := require.New(t)

	incomplete := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{AuthorizationEndpoint: "https://old.example.com/auth"})
	}))
	t.Cleanup(incomplete.Close)
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")
	h := newPendingEditHarness(t, incomplete.URL)
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out.Err != nil && !errors.Is(out.Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond)
	r.ErrorContains(h.get("default", "sso").Err, "token endpoint not specified")

	h.edit(t, func(p *kgateway.OAuth2Provider) { p.IssuerURI = new(newIssuer.URL) })
	h.waitPending(t, newIssuer.URL)
	require.Eventually(t, func() bool {
		return errors.Is(h.get("default", "sso").Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond, "the extension should report the new issuer pending")
	r.ErrorContains(h.get("default", "sso").Err, newIssuer.URL+wellKnownOpenIDConfPath)

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "sso")) == "https://new.example.com/token"
	}, 10*time.Second, 10*time.Millisecond)
}

// TestOIDCIssuerEditNeverActivatesPreviousIssuer asserts an issuer the extension never worked
// with does not become active once the extension names another one. Issuer A's document is
// complete, but the extension is rejected because its JWKS backend is missing; it is then
// re-pointed at issuer B, and the backend appears while B is pending. The first working config
// must be built from B's document, not A's.
func TestOIDCIssuerEditNeverActivatesPreviousIssuer(t *testing.T) {
	r := require.New(t)
	ctx := t.Context()

	oldIssuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://old.example.com/token",
			AuthorizationEndpoint: "https://old.example.com/auth",
		})
	}))
	t.Cleanup(oldIssuer.Close)
	newIssuer := newGatedIssuer(t, "https://new.example.com/token")

	ext := oauth2Extension("default", "sso", oldIssuer.URL)
	jwksURI := kgateway.HttpsUri("https://keys.example.com/keys")
	ext.Spec.OAuth2.JWT = &kgateway.OAuth2JWTConfig{
		JWKSURI: &jwksURI,
		JWKSBackendRef: &gwv1.BackendObjectReference{
			Kind: new(gwv1.Kind("Service")),
			Name: "jwks",
			Port: new(gwv1.PortNumber(80)),
		},
		AccessToken: &kgateway.OAuth2JWTProcessingConfig{},
	}
	h := &pendingEditHarness{oidcHarness: newOIDCHarness(t, nil, append(oauth2Namespace("default"), ext)...)}
	require.Eventually(t, func() bool {
		out := h.get("default", "sso")
		return out != nil && out.Err != nil && !errors.Is(out.Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond)
	r.ErrorContains(h.get("default", "sso").Err, "JWKS backend", "the missing JWKS backend should reject the extension")
	h.extensions.Register(func(ev krt.Event[TrafficPolicyGatewayExtensionIR]) {
		if ev.New != nil && ev.New.Name == "default/sso" {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.seen = append(h.seen, ev.New)
		}
	})

	h.edit(t, func(p *kgateway.OAuth2Provider) { p.IssuerURI = new(newIssuer.URL) })
	h.waitPending(t, newIssuer.URL)

	_, err := h.client.Kube().CoreV1().Services("default").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "jwks", Namespace: "default"},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}},
		},
	}, metav1.CreateOptions{})
	r.NoError(err)
	require.Eventually(t, func() bool {
		return errors.Is(h.get("default", "sso").Err, errOIDCDiscoveryPending)
	}, 10*time.Second, 10*time.Millisecond, "with its backend present, the extension should wait for the new issuer")
	r.ErrorContains(h.get("default", "sso").Err, newIssuer.URL+wellKnownOpenIDConfPath)

	newIssuer.release(0)
	require.Eventually(t, func() bool {
		return tokenEndpointOf(h.get("default", "sso")) == "https://new.example.com/token"
	}, 10*time.Second, 10*time.Millisecond)

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, out := range h.seen {
		r.NotEqual("https://old.example.com/token", tokenEndpointOf(out),
			"the previous issuer, which never worked, should never become active")
	}
}
