package trafficpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/utils/ptr"

	kgwv1a1 "github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

// testExtensionSource identifies the GatewayExtension the tests discover as.
var testExtensionSource = ir.ObjectSource{Namespace: "ns", Name: "ext"}

// testDiscoverer is a started discoverer whose targets the test sets directly, standing in for
// the targets collection the GatewayExtensions produce.
type testDiscoverer struct {
	*oidcProviderConfigDiscoverer
	targets krt.StaticCollection[discoveryTarget]
	// ctx is the context the discoverer was started with.
	ctx context.Context
	// updates counts the state updates published, which is what re-translates extensions.
	updates atomic.Int64
}

// newTestDiscoverer returns a started discoverer with short intervals, so refresh behavior is
// observable in tests. Nothing refreshes unless the test calls refreshSync or refreshLoop.
func newTestDiscoverer(t *testing.T) *testDiscoverer {
	return newTestDiscovererWithContext(t, t.Context())
}

func newTestDiscovererWithContext(t *testing.T, ctx context.Context) *testDiscoverer {
	t.Helper()
	targets := krt.NewMutableCollection[discoveryTarget](nil, nil)
	d := &testDiscoverer{
		oidcProviderConfigDiscoverer: newOIDCProviderConfigDiscoverer(targets.AsCollection()),
		targets:                      targets,
		ctx:                          ctx,
	}
	d.cacheRefreshInterval = 50 * time.Millisecond
	d.failureRetryInterval = 20 * time.Millisecond
	d.states.AsCollection().Register(func(ev krt.Event[oidcDiscoveryState]) {
		if ev.New != nil {
			d.updates.Add(1)
		}
	})
	require.True(t, d.start(ctx), "discoverer should start")
	return d
}

func testKey(issuerURI string, tlsValidation *ir.UpstreamTLSValidation) discoveryKey {
	return discoveryKey{issuerURI: issuerURI, tlsDigest: tlsDigest(tlsValidation)}
}

// testTarget is the target of ext reading issuerURI, validated with tlsValidation, as
// newOIDCDiscoveryTargets resolves it.
func testTarget(ext ir.ObjectSource, issuerURI string, tlsValidation *ir.UpstreamTLSValidation) discoveryTarget {
	discoveryURL, err := oidcDiscoveryURL(issuerURI)
	if err != nil {
		panic(err)
	}
	return discoveryTarget{
		ext:          ext.ResourceName(),
		namespace:    ext.Namespace,
		key:          testKey(issuerURI, tlsValidation),
		discoveryURL: discoveryURL,
		tls:          tlsValidation,
	}
}

// setTarget points ext at issuerURI, validated with tlsValidation, as a translation of it would.
func (d *testDiscoverer) setTarget(ext ir.ObjectSource, issuerURI string, tlsValidation *ir.UpstreamTLSValidation) {
	d.targets.UpdateObject(testTarget(ext, issuerURI, tlsValidation))
}

// refreshOnce runs a refresh pass under the discoverer's context.
func (d *testDiscoverer) refreshOnce() {
	d.oidcProviderConfigDiscoverer.refreshOnce(d.ctx)
}

// dropTarget records that ext no longer relies on discovery, or is gone.
func (d *testDiscoverer) dropTarget(ext ir.ObjectSource) {
	d.targets.DeleteObject(ext.ResourceName())
}

func (d *testDiscoverer) stateOf(ext ir.ObjectSource) *oidcDiscoveryState {
	return d.states.GetKey(ext.ResourceName())
}

// load returns a copy of the cached entry at key.
func (d *testDiscoverer) load(key discoveryKey) (discoveryEntry, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.entries[key]
	if !ok {
		return discoveryEntry{}, false
	}
	return *e, true
}

// expire makes the entries at keys due for a refresh.
func (d *testDiscoverer) expire(keys ...discoveryKey) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, key := range keys {
		d.entries[key].expiry = time.Time{}
	}
}

// hasClient reports whether an http client for the trust configuration digest is kept.
func (d *testDiscoverer) hasClient(digest string) bool {
	d.clients.mu.Lock()
	defer d.clients.mu.Unlock()
	_, ok := d.clients.clients[digest]
	return ok
}

// discoverSync points ext at issuerURI and waits for the state it builds from to settle on that
// entry, returning what a translation of it then sees.
func discoverSync(
	t *testing.T,
	d *testDiscoverer,
	ext ir.ObjectSource,
	issuerURI string,
	tlsValidation *ir.UpstreamTLSValidation,
) (*oidcProviderConfig, error) {
	t.Helper()
	d.setTarget(ext, issuerURI, tlsValidation)
	key := testKey(issuerURI, tlsValidation)
	var state *oidcDiscoveryState
	require.Eventually(t, func() bool {
		// States are published under d.mu, so a settled entry ext reads has published its state.
		d.mu.Lock()
		defer d.mu.Unlock()
		e := d.entries[key]
		if e == nil || !e.settled() {
			return false
		}
		if _, reads := e.exts[ext.ResourceName()]; !reads {
			return false
		}
		state = d.stateOf(ext)
		return true
	}, 10*time.Second, 5*time.Millisecond, "discovery of %s should settle", issuerURI)
	return state.cfg, state.err
}

// refreshSync runs a refresh pass and waits for the discoveries it started to complete.
func refreshSync(t *testing.T, d *testDiscoverer) {
	t.Helper()
	d.refreshOnce()
	waitIdle(t, d)
}

// waitIdle waits until no discovery holds a slot.
func waitIdle(t *testing.T, d *testDiscoverer) {
	t.Helper()
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.inFlight == 0
	}, 10*time.Second, 5*time.Millisecond, "discoveries in flight should complete")
}

// waitUpdates waits for the published state updates to stop changing, and returns their count.
func waitUpdates(t *testing.T, d *testDiscoverer) int64 {
	t.Helper()
	return waitStable(t, d.updates.Load)
}

// waitStable waits until two samples of count taken a settle period apart agree, and returns
// that count.
func waitStable(t *testing.T, count func() int64) int64 {
	t.Helper()
	var last int64 = -1
	require.Eventually(t, func() bool {
		n := count()
		settled := n == last
		last = n
		return settled
	}, 5*time.Second, 50*time.Millisecond, "count should stop changing")
	return last
}

func TestOIDCConfigDiscovery(t *testing.T) {
	tests := []struct {
		name           string
		setupServer    func() *httptest.Server
		expectedConfig *oidcProviderConfig
		expectError    bool
		errorContains  string
	}{
		{
			name: "successful discovery",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					require.Equal(t, "/.well-known/openid-configuration", r.URL.Path)
					require.Equal(t, "application/json", r.Header.Get("Accept"))
					require.Equal(t, "kgateway/oidc-discovery", r.Header.Get("User-Agent"))

					config := oidcProviderConfig{
						TokenEndpoint:         "https://example.com/token",
						AuthorizationEndpoint: "https://example.com/auth",
						EndSessionEndpoint:    new("https://example.com/logout"),
					}
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(config)
				}))
			},
			expectedConfig: &oidcProviderConfig{
				TokenEndpoint:         "https://example.com/token",
				AuthorizationEndpoint: "https://example.com/auth",
				EndSessionEndpoint:    new("https://example.com/logout"),
			},
			expectError: false,
		},
		{
			name: "successful discovery without end session endpoint",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					config := oidcProviderConfig{
						TokenEndpoint:         "https://example.com/token",
						AuthorizationEndpoint: "https://example.com/auth",
					}
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(config)
				}))
			},
			expectedConfig: &oidcProviderConfig{
				TokenEndpoint:         "https://example.com/token",
				AuthorizationEndpoint: "https://example.com/auth",
			},
			expectError: false,
		},
		{
			name: "server returns 404",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}))
			},
			expectError:   true,
			errorContains: "unexpected status code 404",
		},
		{
			name: "server returns 500",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				}))
			},
			expectError:   true,
			errorContains: "unexpected status code 500",
		},
		{
			name: "invalid JSON response",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Write([]byte("invalid json"))
				}))
			},
			expectError:   true,
			errorContains: "error decoding OpenID provider config",
		},
		{
			name: "empty response",
			setupServer: func() *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Write([]byte("{}"))
				}))
			},
			expectedConfig: &oidcProviderConfig{},
			expectError:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := require.New(t)

			// Setup test server
			server := tt.setupServer()
			defer server.Close()

			// Parse server URL to get the issuer
			issuerURL, err := url.Parse(server.URL)
			r.NoError(err)
			issuer := issuerURL.String()

			// Create new OIDC config discovery instance for each test
			o := newTestDiscoverer(t)

			// Test the discovery
			config, err := discoverSync(t, o, testExtensionSource, issuer, nil)

			if tt.expectError {
				r.Error(err)
				if tt.errorContains != "" {
					r.Contains(err.Error(), tt.errorContains)
				}
				r.Contains(err.Error(), issuer+wellKnownOpenIDConfPath, "the error should name the discovery URL")
				r.Nil(config)
				return
			}

			// validate response
			r.NoError(err)
			r.NotNil(config)
			r.Equal(tt.expectedConfig.TokenEndpoint, config.TokenEndpoint)
			r.Equal(tt.expectedConfig.AuthorizationEndpoint, config.AuthorizationEndpoint)
			if tt.expectedConfig.EndSessionEndpoint != nil {
				r.NotNil(config.EndSessionEndpoint)
				r.Equal(*tt.expectedConfig.EndSessionEndpoint, *config.EndSessionEndpoint)
			} else {
				r.Nil(config.EndSessionEndpoint)
			}
		})
	}
}

func TestOIDCConfigDiscoveryCache(t *testing.T) {
	r := require.New(t)

	server, requestCount := newHealthyIssuer(t, "https://example.com/token")
	issuer := server.URL
	o := newTestDiscoverer(t)

	// First call should make HTTP request
	config1, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.NotNil(config1)
	r.Equal(int64(1), requestCount.Load())

	// Second call should use cache
	config2, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.NotNil(config2)
	r.Equal(int64(1), requestCount.Load()) // Should still be 1, no new request

	// Verify configs are the same
	r.Equal(config1.TokenEndpoint, config2.TokenEndpoint)
	r.Equal(config1.AuthorizationEndpoint, config2.AuthorizationEndpoint)
}

// TestOIDCConfigDiscoveryFailureIsCached asserts that a discovery failure is served from the
// cache, so a GatewayExtension re-translated for an unrelated reason does not start another
// discovery of a provider already known to be unreachable.
func TestOIDCConfigDiscoveryFailureIsCached(t *testing.T) {
	r := require.New(t)

	var requestCount atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.Error(err)
	r.Nil(cfg)
	// 404 is unrecoverable, so exactly one request is made.
	r.Equal(int64(1), requestCount.Load())

	cfg, err = discoverSync(t, o, testExtensionSource, issuer, nil)
	r.Error(err)
	r.Nil(cfg)
	r.Equal(int64(1), requestCount.Load(), "failed discovery should be served from cache")
}

// TestOIDCConfigDiscoveryConcurrentDedup asserts that extensions sharing an issuer share one
// discovery, however many of them appear at once.
func TestOIDCConfigDiscoveryConcurrentDedup(t *testing.T) {
	r := require.New(t)

	var requestCount atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requestCount.Add(1)
		// Simulate a slow upstream so the extensions overlap.
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	const extensions = 10
	for i := range extensions {
		o.setTarget(extSource("ns", i), issuer, nil)
	}
	for i := range extensions {
		cfg, err := discoverSync(t, o, extSource("ns", i), issuer, nil)
		r.NoError(err)
		r.Equal("https://example.com/token", cfg.TokenEndpoint)
	}
	r.Equal(int64(1), requestCount.Load(), "extensions sharing an issuer should share one discovery")
}

func TestOIDCConfigDiscoveryIssuerPath(t *testing.T) {
	tests := []struct {
		name          string
		issuerPath    string
		discoveryPath string
	}{
		{name: "root", discoveryPath: "/.well-known/openid-configuration"},
		{name: "root with trailing slash", issuerPath: "/", discoveryPath: "/.well-known/openid-configuration"},
		{name: "tenant", issuerPath: "/tenant", discoveryPath: "/tenant/.well-known/openid-configuration"},
		{name: "tenant with trailing slash", issuerPath: "/tenant/", discoveryPath: "/tenant/.well-known/openid-configuration"},
		{name: "multiple trailing slashes", issuerPath: "/tenant//", discoveryPath: "/tenant/.well-known/openid-configuration"},
		{name: "escaped path", issuerPath: "/tenant%2Fname/", discoveryPath: "/tenant%2Fname/.well-known/openid-configuration"},
		{name: "interior slashes", issuerPath: "/tenant//name/", discoveryPath: "/tenant//name/.well-known/openid-configuration"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := oidcProviderConfig{
				TokenEndpoint:         "https://example.com/token",
				AuthorizationEndpoint: "https://example.com/auth",
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.EscapedPath() != tt.discoveryPath {
					http.NotFound(w, req)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(want)
			}))
			defer server.Close()

			issuer := server.URL + tt.issuerPath
			o := newTestDiscoverer(t)
			cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
			require.NoError(t, err)
			require.Equal(t, &want, cfg)
			require.Equal(t, issuer, o.stateOf(testExtensionSource).key.issuerURI)
		})
	}
}

func TestOIDCConfigDiscoveryInvalidIssuerURL(t *testing.T) {
	_, err := oidcDiscoveryURL("://invalid-url")
	require.ErrorContains(t, err, "error parsing discovery URL")
}

// TestOIDCConfigDiscoveryErrorMasksCredentials asserts a discovery failure names the discovery
// URL without leaking the password from the issuer URI, whether the provider answers with an
// error status or cannot be reached at all.
func TestOIDCConfigDiscoveryErrorMasksCredentials(t *testing.T) {
	tests := []struct {
		name string
		// closeServer makes discovery fail in the transport rather than on the status code.
		closeServer   bool
		errorContains string
	}{
		{
			name:          "unexpected status code",
			errorContains: "client:xxxxx@",
		},
		{
			name:          "transport failure",
			closeServer:   true,
			errorContains: "client:***@",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := require.New(t)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()
			if tt.closeServer {
				server.Close()
			}

			issuerURL, err := url.Parse(server.URL)
			r.NoError(err)
			issuerURL.User = url.UserPassword("client", "s3cret")
			issuer := issuerURL.String()
			o := newTestDiscoverer(t)

			_, err = discoverSync(t, o, testExtensionSource, issuer, nil)
			r.Error(err)
			r.Contains(err.Error(), tt.errorContains+issuerURL.Host+wellKnownOpenIDConfPath)
			r.NotContains(err.Error(), "s3cret", "the password should be masked")
		})
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name     string
		rawURL   string
		expected string
	}{
		{
			name:     "no userinfo",
			rawURL:   "https://idp.example.com/tenant/.well-known/openid-configuration",
			expected: "https://idp.example.com/tenant/.well-known/openid-configuration",
		},
		{
			name:     "password is masked",
			rawURL:   "https://client:s3cret@idp.example.com/tenant",
			expected: "https://client:xxxxx@idp.example.com/tenant",
		},
		{
			name:     "query is kept",
			rawURL:   "https://idp.example.com/tenant/v2.0/.well-known/openid-configuration?p=b2c_1_signin",
			expected: "https://idp.example.com/tenant/v2.0/.well-known/openid-configuration?p=b2c_1_signin",
		},
		{
			name:     "invalid URL",
			rawURL:   "://invalid-url",
			expected: "<invalid URL>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, redactURL(tt.rawURL))
		})
	}
}

// TestOIDCConfigDiscoveryFailureBacksOff asserts consecutive failures are retried with an
// exponential backoff capped at cacheRefreshInterval, so a multi-hour provider outage is not
// polled at the base interval for its whole duration.
func TestOIDCConfigDiscoveryFailureBacksOff(t *testing.T) {
	r := require.New(t)

	o := newTestDiscoverer(t)
	o.failureRetryInterval = time.Second
	o.cacheRefreshInterval = 4 * time.Second
	discoveryErr := errors.New("boom")

	// failures=1 -> 1s, 2 -> 2s, 3 -> 4s, then capped at cacheRefreshInterval.
	for _, tc := range []struct {
		priorFailures int
		wantTTL       time.Duration
	}{
		{priorFailures: 0, wantTTL: time.Second},
		{priorFailures: 1, wantTTL: 2 * time.Second},
		{priorFailures: 2, wantTTL: 4 * time.Second},
		{priorFailures: 3, wantTTL: 4 * time.Second},
		{priorFailures: 40, wantTTL: 4 * time.Second}, // no overflow at high failure counts
	} {
		before := time.Now()
		result := o.newResult(nil, discoveryErr, tc.priorFailures)
		r.Equal(tc.priorFailures+1, result.failures)
		ttl := result.expiry.Sub(before)
		r.GreaterOrEqual(ttl, tc.wantTTL, "ttl for %d prior failures", tc.priorFailures)
		r.Less(ttl, tc.wantTTL+time.Second, "ttl for %d prior failures", tc.priorFailures)
	}

	// A success resets to the full refresh interval.
	success := o.newResult(&oidcProviderConfig{}, nil, 9)
	r.Equal(0, success.failures)
	r.Greater(time.Until(success.expiry), 3*time.Second)
}

// TestOIDCConfigDiscoveryShutdownDoesNotClobberCache asserts a refresh interrupted by shutdown
// leaves cached configs alone. Overwriting a healthy entry with "context canceled" would set Err
// on every OAuth2 extension on the way out.
func TestOIDCConfigDiscoveryShutdownDoesNotClobberCache(t *testing.T) {
	r := require.New(t)

	// Block the handler until the test releases it, so cancellation can land mid-flight.
	release := make(chan struct{})
	var serving atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if serving.Load() {
			serving.Store(false)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	defer server.Close()
	defer close(release)

	issuer := server.URL
	key := testKey(issuer, nil)
	ctx, cancel := context.WithCancel(t.Context())
	o := newTestDiscovererWithContext(t, ctx)

	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.NotNil(cfg)
	updates := waitUpdates(t, o)

	// Cancelled while a refresh is in flight.
	serving.Store(true)
	o.expire(key)
	o.refreshOnce()
	require.Eventually(t, func() bool { return !serving.Load() }, 5*time.Second, 10*time.Millisecond,
		"handler should have been entered")
	cancel()
	waitIdle(t, o)

	got, ok := o.load(key)
	r.True(ok, "entry should still be cached")
	r.NoError(got.err, "cached config should survive shutdown")
	r.Equal("https://example.com/token", got.cfg.TokenEndpoint)
	r.Nil(got.flight, "the interrupted refresh should have released the entry")
	r.Equal(updates, waitUpdates(t, o), "shutdown should not publish anything")

	// And nothing starts once shut down.
	o.expire(key)
	o.refreshOnce()
	o.mu.Lock()
	r.Zero(o.inFlight)
	o.mu.Unlock()
}

// TestOIDCDiscovererRunClampsNonPositiveInterval guards against time.NewTicker panicking when a
// discoverer is built with a zero interval, as the pruning test does.
func TestOIDCDiscovererRunClampsNonPositiveInterval(t *testing.T) {
	o := newOIDCProviderConfigDiscoverer(krt.NewStaticCollection[discoveryTarget](nil, nil))
	o.failureRetryInterval = 0
	o.cacheRefreshInterval = 0

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		o.run(ctx) // must not panic
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("run() did not return after context cancellation")
	}
}

// TestOIDCConfigDiscoveryRetriesFailureAndRecovers covers the regression in
// https://github.com/kgateway-dev/kgateway/issues/14497: an issuer that is unreachable when
// the config is first discovered must be re-discovered by the refresh loop, and the recovery
// must re-translate the GatewayExtension so it stops reporting the error.
func TestOIDCConfigDiscoveryRetriesFailureAndRecovers(t *testing.T) {
	r := require.New(t)

	// Serve the 521 from the issue report until the test flips the switch, mirroring a
	// provider that is still starting up while the control plane translates.
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(521)
			return
		}
		config := oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
			JWKSURI:               "https://example.com/keys",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(config)
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	// Initial translation fails, exactly as reported in the issue.
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.Error(err)
	r.Nil(cfg)
	r.Contains(err.Error(), "unexpected status code 521")

	// While the provider is still down, refreshing must not report a change: the error is
	// identical, so krt should not be churned.
	updates := waitUpdates(t, o)
	o.expire(testKey(issuer, nil))
	refreshSync(t, o)
	r.Equal(updates, waitUpdates(t, o), "an unchanged failure should not re-translate the extension")

	// The provider comes back.
	healthy.Store(true)

	// The refresh loop re-discovers and reports the changed outcome.
	o.expire(testKey(issuer, nil))
	refreshSync(t, o)
	r.Greater(waitUpdates(t, o), updates, "recovery should re-translate the extension")

	// A subsequent translation now sees the discovered config instead of the latched error.
	cfg, err = discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.NotNil(cfg)
	r.Equal("https://example.com/token", cfg.TokenEndpoint)
	r.Equal("https://example.com/keys", cfg.JWKSURI)
}

// TestProviderBlipKeepsCachedConfig is the mirror image of
// TestOIDCConfigDiscoveryRetriesFailureAndRecovers: the provider starts healthy and then blips.
// A refresh failure must not withdraw a configuration that was discovered successfully -- it
// should keep serving the last known good config and just retry.
func TestProviderBlipKeepsCachedConfig(t *testing.T) {
	r := require.New(t)

	var healthy atomic.Bool
	healthy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	// Steady state: discovery succeeded, translation is serving a real config.
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.Equal("https://example.com/token", cfg.TokenEndpoint)

	// The provider blips and a refresh pass lands in the window.
	healthy.Store(false)
	updates := waitUpdates(t, o)
	o.expire(testKey(issuer, nil))
	refreshSync(t, o)
	r.Equal(updates, waitUpdates(t, o), "a transient refresh failure should not re-translate the extension")

	// What the next translation sees.
	cfg, err = discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err, "the last known good config should still be served during a blip")
	r.NotNil(cfg, "the last known good config should still be served during a blip")
	r.Equal("https://example.com/token", cfg.TokenEndpoint)
}

// TestProviderBlipBacksOffAndPicksUpChanges guards the two things retaining a config through a
// failure must not cost us: the retry must still back off while the provider is down, and the
// entry must not be latched -- once the provider returns with a *different* document, the change
// has to propagate.
func TestProviderBlipBacksOffAndPicksUpChanges(t *testing.T) {
	r := require.New(t)

	var token atomic.Value
	token.Store("https://example.com/token")
	var healthy atomic.Bool
	healthy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusNotFound) // unrecoverable, so the blip resolves fast
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         token.Load().(string),
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)
	o.failureRetryInterval = time.Second
	o.cacheRefreshInterval = 4 * time.Second

	_, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)

	// Two failed refresh passes while stale-serving: the retry backs off 1s -> 2s rather than
	// hammering the provider for the length of the outage.
	healthy.Store(false)
	for _, want := range []time.Duration{time.Second, 2 * time.Second} {
		before := time.Now()
		o.expire(testKey(issuer, nil))
		refreshSync(t, o)

		result, ok := o.load(testKey(issuer, nil))
		r.True(ok)
		r.NotNil(result.cfg, "the last known good config must be retained across every failure")
		r.NoError(result.err)
		ttl := result.expiry.Sub(before)
		r.GreaterOrEqual(ttl, want)
		r.Less(ttl, want+time.Second)
	}

	// The provider comes back, with a different token endpoint than we cached.
	token.Store("https://example.com/token/v2")
	healthy.Store(true)

	o.expire(testKey(issuer, nil))
	refreshSync(t, o)
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.Equal("https://example.com/token/v2", cfg.TokenEndpoint)

	result, ok := o.load(testKey(issuer, nil))
	r.True(ok)
	r.Equal(0, result.failures, "a successful refresh resets the backoff")
}

// TestOIDCConfigDiscoveryRefreshLoopRecovers exercises the same recovery through the running
// refresh loop rather than by refreshing explicitly.
func TestOIDCConfigDiscoveryRefreshLoopRecovers(t *testing.T) {
	r := require.New(t)

	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusNotFound) // unrecoverable, so no retry backoff
			return
		}
		config := oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(config)
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	_, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.Error(err)

	go o.refreshLoop(t.Context())

	healthy.Store(true)

	require.Eventually(t, func() bool {
		cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
		return err == nil && cfg != nil && cfg.TokenEndpoint == "https://example.com/token"
	}, 5*time.Second, 10*time.Millisecond, "refresh loop should re-discover the recovered provider")
}

// TestOIDCConfigDiscoveryPrunesDeletedIssuers asserts an entry no extension reads any more is
// dropped, with its state, and no longer polled.
func TestOIDCConfigDiscoveryPrunesDeletedIssuers(t *testing.T) {
	r := require.New(t)

	server, requestCount := newHealthyIssuer(t, "https://example.com/token")
	issuer := server.URL
	key := testKey(issuer, nil)
	o := newTestDiscoverer(t)

	_, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err)
	r.Equal(int64(1), requestCount.Load())

	// While the extension exists, its entry is refreshed.
	o.expire(key)
	refreshSync(t, o)
	r.Equal(int64(2), requestCount.Load())

	// The extension goes away, or stops relying on discovery.
	o.dropTarget(testExtensionSource)
	require.Eventually(t, func() bool {
		_, cached := o.load(key)
		return !cached && o.stateOf(testExtensionSource) == nil
	}, 5*time.Second, 5*time.Millisecond, "an entry nothing reads should be dropped with its state")

	refreshSync(t, o)
	r.Equal(int64(2), requestCount.Load(), "a dropped entry should not be polled")
}

// TestOIDCDiscoveryRequired pins the predicate that defines "this extension reads a discovered
// config". buildOAuth2ProviderConfig and newOIDCDiscoveryTargets both use it, so a change here
// silently changes which issuers are polled: widening it polls issuers nobody reads, narrowing it
// leaves extensions pending forever.
func TestOIDCDiscoveryRequired(t *testing.T) {
	const uri = kgwv1a1.HttpsUri("https://idp.example.com/x")
	issuer := "https://idp.example.com"

	// allExplicit is the only shape that does not need discovery while still naming an issuer.
	allExplicit := func() *kgwv1a1.OAuth2Provider {
		return &kgwv1a1.OAuth2Provider{
			IssuerURI:             &issuer,
			TokenEndpoint:         ptr.To(uri),
			AuthorizationEndpoint: ptr.To(uri),
			EndSessionEndpoint:    ptr.To(uri),
		}
	}

	tests := []struct {
		name string
		in   *kgwv1a1.OAuth2Provider
		want bool
	}{
		{name: "nil provider", in: nil, want: false},
		{name: "no issuer at all", in: &kgwv1a1.OAuth2Provider{}, want: false},
		{
			name: "no issuer, endpoints explicit",
			in:   &kgwv1a1.OAuth2Provider{TokenEndpoint: ptr.To(uri), AuthorizationEndpoint: ptr.To(uri)},
			want: false,
		},
		{name: "issuer only", in: &kgwv1a1.OAuth2Provider{IssuerURI: &issuer}, want: true},
		{name: "issuer and every endpoint explicit", in: allExplicit(), want: false},
		{
			name: "issuer, token endpoint missing",
			in: func() *kgwv1a1.OAuth2Provider {
				p := allExplicit()
				p.TokenEndpoint = nil
				return p
			}(),
			want: true,
		},
		{
			name: "issuer, authorization endpoint missing",
			in: func() *kgwv1a1.OAuth2Provider {
				p := allExplicit()
				p.AuthorizationEndpoint = nil
				return p
			}(),
			want: true,
		},
		{
			name: "issuer, end session endpoint missing",
			in: func() *kgwv1a1.OAuth2Provider {
				p := allExplicit()
				p.EndSessionEndpoint = nil
				return p
			}(),
			want: true,
		},
		{
			name: "issuer, endpoints explicit, JWT without jwksURI",
			in: func() *kgwv1a1.OAuth2Provider {
				p := allExplicit()
				p.JWT = &kgwv1a1.OAuth2JWTConfig{}
				return p
			}(),
			want: true,
		},
		{
			name: "issuer, endpoints explicit, JWT with jwksURI",
			in: func() *kgwv1a1.OAuth2Provider {
				p := allExplicit()
				p.JWT = &kgwv1a1.OAuth2JWTConfig{JWKSURI: ptr.To(uri)}
				return p
			}(),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, oidcDiscoveryRequired(tt.in))
		})
	}
}

// TestOIDCConfigDiscoveryNullDocument asserts a provider answering with a JSON null is reported
// as a failure, and retried like one: otherwise the entry would never settle, and the extension
// would stay pending without ever being retried.
func TestOIDCConfigDiscoveryNullDocument(t *testing.T) {
	r := require.New(t)

	var valid atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !valid.Load() {
			w.Write([]byte("null"))
			return
		}
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://example.com/token",
			AuthorizationEndpoint: "https://example.com/auth",
		})
	}))
	defer server.Close()

	issuer := server.URL
	o := newTestDiscoverer(t)

	_, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.ErrorContains(err, "empty OpenID provider config at "+issuer+wellKnownOpenIDConfPath)

	valid.Store(true)
	o.expire(testKey(issuer, nil))
	refreshSync(t, o)
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, nil)
	r.NoError(err, "the extension should recover once the provider serves a document")
	r.Equal("https://example.com/token", cfg.TokenEndpoint)
}

func TestDiscoveryTargetEquals(t *testing.T) {
	base := discoveryTarget{
		ext:          "ext",
		namespace:    "ns",
		key:          testKey("https://idp.example.com", nil),
		discoveryURL: "https://idp.example.com" + wellKnownOpenIDConfPath,
	}
	require.True(t, base.Equals(base))

	// tls is covered by key.tlsDigest.
	withTLS := base
	withTLS.tls = &ir.UpstreamTLSValidation{}
	require.True(t, base.Equals(withTLS), "trust material is compared through the key's digest")

	for name, change := range map[string]func(*discoveryTarget){
		"ext":          func(t *discoveryTarget) { t.ext = "other" },
		"namespace":    func(t *discoveryTarget) { t.namespace = "other" },
		"issuer":       func(t *discoveryTarget) { t.key.issuerURI = "https://other.example.com" },
		"trust":        func(t *discoveryTarget) { t.key.tlsDigest = "digest" },
		"discoveryURL": func(t *discoveryTarget) { t.discoveryURL = "https://other.example.com" },
	} {
		other := base
		change(&other)
		require.False(t, base.Equals(other), "a different %s should not be equal", name)
	}
}

func TestOIDCDiscoveryStateEquals(t *testing.T) {
	base := oidcDiscoveryState{
		ext: "ext",
		key: testKey("https://idp.example.com", nil),
		cfg: &oidcProviderConfig{TokenEndpoint: "https://idp.example.com/token"},
	}
	require.True(t, base.Equals(base))

	sameCfg := base
	sameCfg.cfg = &oidcProviderConfig{TokenEndpoint: "https://idp.example.com/token"}
	require.True(t, base.Equals(sameCfg), "configs are compared by value")

	failed := oidcDiscoveryState{ext: "ext", key: base.key, err: errors.New("boom")}
	failedAgain := oidcDiscoveryState{ext: "ext", key: base.key, err: errors.New("boom")}
	require.True(t, failed.Equals(failedAgain), "errors are compared by message")

	for name, other := range map[string]oidcDiscoveryState{
		"ext": {ext: "other", key: base.key, cfg: base.cfg},
		"key": {ext: "ext", key: testKey("https://other.example.com", nil), cfg: base.cfg},
		"cfg": {ext: "ext", key: base.key, cfg: &oidcProviderConfig{TokenEndpoint: "https://other.example.com/token"}},
		"err": {ext: "ext", key: base.key, err: errors.New("boom")},
	} {
		require.False(t, base.Equals(other), "a different %s should not be equal", name)
	}
	require.False(t, failed.Equals(oidcDiscoveryState{ext: "ext", key: base.key, err: errors.New("other")}),
		"a different error message should not be equal")
}

// TestDiscoveryTargetAccepts pins which published states an extension builds from: its own
// entry's outcome, or a working document for the same issuer under other trust material.
func TestDiscoveryTargetAccepts(t *testing.T) {
	ca := &ir.UpstreamTLSValidation{CAPEM: "ca"}
	target := discoveryTarget{key: testKey("https://idp.example.com", nil)}
	doc := &oidcProviderConfig{TokenEndpoint: "https://idp.example.com/token"}

	tests := []struct {
		name  string
		state *oidcDiscoveryState
		want  bool
	}{
		{name: "no state", state: nil, want: false},
		{name: "own entry's document", state: &oidcDiscoveryState{key: target.key, cfg: doc}, want: true},
		{name: "own entry's failure", state: &oidcDiscoveryState{key: target.key, err: errors.New("boom")}, want: true},
		{
			name:  "own entry pending",
			state: &oidcDiscoveryState{key: target.key, err: pendingDiscoveryErr("https://idp.example.com", "")},
			want:  true,
		},
		{
			name:  "same issuer's document under other trust material",
			state: &oidcDiscoveryState{key: testKey("https://idp.example.com", ca), cfg: doc},
			want:  true,
		},
		{
			name:  "same issuer's failure under other trust material",
			state: &oidcDiscoveryState{key: testKey("https://idp.example.com", ca), err: errors.New("boom")},
			want:  false,
		},
		{
			name:  "another issuer's document",
			state: &oidcDiscoveryState{key: testKey("https://other.example.com", nil), cfg: doc},
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, target.accepts(tt.state))
		})
	}
}

// TestOIDCCARotationKeepsWorkingDocument asserts a change to the trust material of an extension's
// issuer, as a CA rotation of its backend makes, keeps the extension on its issuer's document
// while the issuer is discovered again under the new trust material, rather than reporting it
// pending; and that the document discovered under the new trust material then replaces it.
func TestOIDCCARotationKeepsWorkingDocument(t *testing.T) {
	r := require.New(t)

	server := newGatedIssuer(t, "https://idp.example.com/token")
	issuer := server.URL
	oldCA := &ir.UpstreamTLSValidation{CAPEM: unrelatedCAPEM(t)}
	newCA := &ir.UpstreamTLSValidation{CAPEM: unrelatedCAPEM(t)}
	o := newTestDiscoverer(t)

	server.release(0)
	_, err := discoverSync(t, o, testExtensionSource, issuer, oldCA)
	r.NoError(err)

	// The CA rotates; the issuer's discovery under the new CA is held.
	o.setTarget(testExtensionSource, issuer, newCA)
	require.Eventually(t, func() bool { return server.requests.Load() == 2 }, 5*time.Second, 5*time.Millisecond)
	rotated := testTarget(testExtensionSource, issuer, newCA)
	for range 10 {
		state := o.stateOf(testExtensionSource)
		r.True(rotated.accepts(state), "the extension should keep building from its issuer's document")
		r.NoError(state.err)
		r.Equal("https://idp.example.com/token", state.cfg.TokenEndpoint)
		time.Sleep(10 * time.Millisecond)
	}

	// Rotated back before that completes: still the same issuer's document.
	o.setTarget(testExtensionSource, issuer, oldCA)
	require.Eventually(t, func() bool { return server.requests.Load() == 3 }, 5*time.Second, 5*time.Millisecond)
	r.True(testTarget(testExtensionSource, issuer, oldCA).accepts(o.stateOf(testExtensionSource)))

	// Rotated again, and this time the discovery completes.
	server.release(2)
	_, err = discoverSync(t, o, testExtensionSource, issuer, oldCA)
	r.NoError(err)
	o.setTarget(testExtensionSource, issuer, newCA)
	require.Eventually(t, func() bool { return server.requests.Load() == 4 }, 5*time.Second, 5*time.Millisecond)
	server.release(3)
	cfg, err := discoverSync(t, o, testExtensionSource, issuer, newCA)
	r.NoError(err)
	r.Equal("https://idp.example.com/token", cfg.TokenEndpoint)
	r.Equal(rotated.key, o.stateOf(testExtensionSource).key, "the new trust material's outcome should replace the kept document")
}
