package trafficpolicy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
)

// flakyIssuer is an issuer that answers 521, as an IdP still starting up does, until healthy is
// set.
func flakyIssuer(t *testing.T, healthy *atomic.Bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if !healthy.Load() {
			w.WriteHeader(521)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(oidcProviderConfig{
			TokenEndpoint:         "https://idp.example.com/token",
			AuthorizationEndpoint: "https://idp.example.com/auth",
		})
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// TestGatewayExtensionRecoversFromOIDCDiscoveryFailure is the regression test for
// https://github.com/kgateway-dev/kgateway/issues/14497. It drives the real krt collection
// built from TranslateGatewayExtensionBuilder, so it covers the mechanism the fix depends on
// end to end: the transform reading the extension's discovered state, the background loop
// re-discovering, and the published state re-translating the extension and clearing
// TrafficPolicyGatewayExtensionIR.Err.
func TestGatewayExtensionRecoversFromOIDCDiscoveryFailure(t *testing.T) {
	var healthy atomic.Bool
	idp, requests := flakyIssuer(t, &healthy)
	h := newOIDCHarness(t, func(o *oidcProviderConfigDiscoverer) {
		// Short intervals so the test does not wait out the production 30s retry floor.
		o.cacheRefreshInterval = 200 * time.Millisecond
		o.failureRetryInterval = 20 * time.Millisecond
	}, append(oauth2Namespace("default"), oauth2Extension("default", "dex-auth", idp.URL))...)
	getIR := func() *TrafficPolicyGatewayExtensionIR { return h.get("default", "dex-auth") }

	// While the provider is down, the extension carries the discovery failure. This is the
	// state the issue reports as permanent.
	require.Eventually(t, func() bool {
		out := getIR()
		return out != nil && out.Err != nil
	}, 10*time.Second, 50*time.Millisecond, "extension should report the discovery failure")
	require.ErrorContains(t, getIR().Err, "unexpected status code 521")
	require.Nil(t, getIR().OAuth2, "no OAuth2 config should be produced while discovery fails")

	// The provider comes back. Nothing about the Kubernetes objects changes, so only the
	// published discovery state can drive the extension out of its failed state.
	healthy.Store(true)

	require.Eventually(t, func() bool {
		out := getIR()
		return out != nil && out.Err == nil && out.OAuth2 != nil
	}, 10*time.Second, 20*time.Millisecond,
		"extension should recover once the provider is reachable, without a control plane restart")

	// The recovered config uses the discovered endpoints.
	cfg := getIR().OAuth2.cfg.GetConfig()
	require.Equal(t, "https://idp.example.com/token", cfg.GetTokenEndpoint().GetUri())
	require.Equal(t, "https://idp.example.com/auth", cfg.GetAuthorizationEndpoint())
	require.Greater(t, requests.Load(), int64(1), "discovery should have been retried")
}

// TestOIDCDiscovererRefreshLoopStopsOnContextCancel asserts the refresh loop exits and stops
// polling once its context is cancelled.
func TestOIDCDiscovererRefreshLoopStopsOnContextCancel(t *testing.T) {
	r := require.New(t)

	server, requests := newHealthyIssuer(t, "https://example.com/token")
	o := newTestDiscoverer(t)
	// Expire immediately so every pass re-discovers, making a still-running loop obvious.
	o.cacheRefreshInterval = 0
	o.failureRetryInterval = 5 * time.Millisecond

	_, err := discoverSync(t, o, testExtensionSource, server.URL, nil)
	r.NoError(err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		o.refreshLoop(ctx)
	}()

	// Wait until the loop is demonstrably polling.
	require.Eventually(t, func() bool {
		return requests.Load() > 2
	}, 5*time.Second, 5*time.Millisecond, "refresh loop should be polling")

	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("refreshLoop() did not return after context cancellation")
	}

	// A refresh the loop started before cancel() landed still runs to completion, so the count
	// can tick up once more after the loop has returned. Wait for it to settle. This cannot mask
	// a loop that is still running: such a loop polls every failureRetryInterval/2, so it would
	// never produce two equal samples a settle period apart.
	countAfterStop := waitStable(t, requests.Load)

	// And it stays stopped.
	time.Sleep(50 * time.Millisecond)
	r.Equal(countAfterStop, requests.Load(), "no polling should happen after cancellation")
}

// TestProviderBlipDoesNotBreakHealthyExtension is the same scenario driven through the real
// krt collection, using the same harness as
// TestGatewayExtensionRecoversFromOIDCDiscoveryFailure. It asserts a working extension is not
// knocked into an error state -- which rejects every TrafficPolicy referencing it -- by a
// provider blip alone, with no Kubernetes object changing.
func TestProviderBlipDoesNotBreakHealthyExtension(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	idp, _ := flakyIssuer(t, &healthy)
	h := newOIDCHarness(t, func(o *oidcProviderConfigDiscoverer) {
		o.cacheRefreshInterval = 100 * time.Millisecond
		o.failureRetryInterval = 100 * time.Millisecond
	}, append(oauth2Namespace("default"), oauth2Extension("default", "dex-auth", idp.URL))...)
	getIR := func() *TrafficPolicyGatewayExtensionIR { return h.get("default", "dex-auth") }

	// Steady state: healthy extension serving a real OAuth2 config.
	require.Eventually(t, func() bool {
		out := getIR()
		return out != nil && out.Err == nil && out.OAuth2 != nil
	}, 10*time.Second, 50*time.Millisecond, "extension should be healthy to begin with")

	// The IdP blips. Nothing about the Kubernetes objects changes.
	healthy.Store(false)

	// Give the refresh loop several passes to do damage, then assert it did not.
	time.Sleep(time.Second)

	out := getIR()
	require.NotNil(t, out)
	if out.Err != nil {
		t.Logf("extension was knocked into an error state by the blip:\n%v", out.Err)
	}
	require.NoError(t, out.Err, "a provider blip must not break a working OAuth2 extension")
	require.NotNil(t, out.OAuth2, "the discovered OAuth2 config must be retained through a blip")
}

func TestOIDCRefreshKeepsWorkingExtension(t *testing.T) {
	tests := []struct {
		name      string
		response  oidcProviderConfig
		configure func(*kgateway.OAuth2Provider)
		retain    bool
	}{
		{
			name:   "empty document",
			retain: true,
		},
		{
			name:     "missing token endpoint",
			response: oidcProviderConfig{AuthorizationEndpoint: "https://idp.example.com/new-auth"},
			retain:   true,
		},
		{
			name:     "missing authorization endpoint",
			response: oidcProviderConfig{TokenEndpoint: "https://idp.example.com/new-token"},
			retain:   true,
		},
		{
			name: "missing JWKS URI for JWT parsing",
			response: oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/new-token",
				AuthorizationEndpoint: "https://idp.example.com/new-auth",
			},
			configure: func(p *kgateway.OAuth2Provider) {
				p.JWT = &kgateway.OAuth2JWTConfig{AccessToken: &kgateway.OAuth2JWTProcessingConfig{}}
			},
			retain: true,
		},
		{
			name:     "explicit token endpoint",
			response: oidcProviderConfig{AuthorizationEndpoint: "https://idp.example.com/new-auth"},
			configure: func(p *kgateway.OAuth2Provider) {
				p.TokenEndpoint = new(kgateway.HttpsUri("https://idp.example.com/explicit-token"))
			},
		},
		{
			name:     "explicit authorization endpoint",
			response: oidcProviderConfig{TokenEndpoint: "https://idp.example.com/new-token"},
			configure: func(p *kgateway.OAuth2Provider) {
				p.AuthorizationEndpoint = new(kgateway.HttpsUri("https://idp.example.com/explicit-auth"))
			},
		},
		{
			name: "explicit JWKS URI",
			response: oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/new-token",
				AuthorizationEndpoint: "https://idp.example.com/new-auth",
			},
			configure: func(p *kgateway.OAuth2Provider) {
				p.JWT = &kgateway.OAuth2JWTConfig{
					AccessToken: &kgateway.OAuth2JWTProcessingConfig{},
					JWKSURI:     new(kgateway.HttpsUri("https://idp.example.com/explicit-keys")),
				}
			},
		},
		{
			name: "JWT settings without token parsing",
			response: oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/new-token",
				AuthorizationEndpoint: "https://idp.example.com/new-auth",
			},
			configure: func(p *kgateway.OAuth2Provider) { p.JWT = &kgateway.OAuth2JWTConfig{} },
		},
		{
			name: "optional logout endpoint removed",
			response: oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/new-token",
				AuthorizationEndpoint: "https://idp.example.com/new-auth",
				JWKSURI:               "https://idp.example.com/new-keys",
			},
		},
		{
			name: "empty document with explicit endpoints",
			configure: func(p *kgateway.OAuth2Provider) {
				p.TokenEndpoint = new(kgateway.HttpsUri("https://idp.example.com/explicit-token"))
				p.AuthorizationEndpoint = new(kgateway.HttpsUri("https://idp.example.com/explicit-auth"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initial := &oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/token",
				AuthorizationEndpoint: "https://idp.example.com/auth",
				JWKSURI:               "https://idp.example.com/keys",
				EndSessionEndpoint:    new("https://idp.example.com/logout"),
			}
			var document atomic.Pointer[oidcProviderConfig]
			document.Store(initial)
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(document.Load())
			}))
			t.Cleanup(idp.Close)

			ext := oauth2Extension("default", "sso", idp.URL)
			if tt.configure != nil {
				tt.configure(ext.Spec.OAuth2)
			}
			h := newOIDCHarness(t, nil, append(oauth2Namespace("default"), ext)...)
			checkExtension := func(cfg *oidcProviderConfig) {
				t.Helper()
				token, auth := cfg.TokenEndpoint, cfg.AuthorizationEndpoint
				if ext.Spec.OAuth2.TokenEndpoint != nil {
					token = ext.Spec.OAuth2.TokenEndpoint.String()
				}
				if ext.Spec.OAuth2.AuthorizationEndpoint != nil {
					auth = ext.Spec.OAuth2.AuthorizationEndpoint.String()
				}
				require.Eventually(t, func() bool {
					out := h.get("default", "sso")
					return out != nil && out.Err == nil && out.OAuth2 != nil &&
						tokenEndpointOf(out) == token && out.OAuth2.cfg.GetConfig().GetAuthorizationEndpoint() == auth
				}, 10*time.Second, 10*time.Millisecond, "extension should serve usable endpoints")
			}
			checkExtension(initial)

			key := testKey(idp.URL, nil)
			refresh := func(failures int, cachedConfig, want *oidcProviderConfig) {
				t.Helper()
				h.discoverer.mu.Lock()
				h.discoverer.entries[key].expiry = time.Time{}
				h.discoverer.mu.Unlock()
				h.discoverer.refreshOnce(t.Context())
				require.Eventually(t, func() bool {
					h.discoverer.mu.Lock()
					defer h.discoverer.mu.Unlock()
					e := h.discoverer.entries[key]
					return e.flight == nil && e.failures == failures
				}, 10*time.Second, 10*time.Millisecond, "refresh should complete with the expected failure count")
				h.discoverer.mu.Lock()
				cached := h.discoverer.entries[key].cfg
				h.discoverer.mu.Unlock()
				require.Equal(t, cachedConfig, cached)
				checkExtension(want)
			}

			document.Store(&tt.response)
			if tt.retain {
				refresh(1, &tt.response, initial)
				refresh(2, &tt.response, initial)
			} else {
				refresh(0, &tt.response, &tt.response)
			}

			recovered := &oidcProviderConfig{
				TokenEndpoint:         "https://idp.example.com/recovered-token",
				AuthorizationEndpoint: "https://idp.example.com/recovered-auth",
				JWKSURI:               "https://idp.example.com/recovered-keys",
			}
			document.Store(recovered)
			refresh(0, recovered, recovered)
		})
	}
}

func TestOIDCRefreshDoesNotBlockOtherNamespaces(t *testing.T) {
	initial := &oidcProviderConfig{
		TokenEndpoint:         "https://idp.example.com/token",
		AuthorizationEndpoint: "https://idp.example.com/auth",
		JWKSURI:               "https://idp.example.com/keys",
	}
	var document atomic.Pointer[oidcProviderConfig]
	document.Store(initial)
	var unavailable atomic.Bool
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if unavailable.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(document.Load())
	}))
	t.Cleanup(idp.Close)

	jwtExt := oauth2Extension("tenant-a", "sso", idp.URL)
	jwtExt.Spec.OAuth2.JWT = &kgateway.OAuth2JWTConfig{AccessToken: &kgateway.OAuth2JWTProcessingConfig{}}
	objects := append(oauth2Namespace("tenant-a"), jwtExt)
	objects = append(objects, oauth2Namespace("tenant-b")...)
	objects = append(objects, oauth2Extension("tenant-b", "sso", idp.URL))
	h := newOIDCHarness(t, nil, objects...)
	check := func(namespace, token string) {
		t.Helper()
		require.Eventually(t, func() bool {
			out := h.get(namespace, "sso")
			return out != nil && out.Err == nil && tokenEndpointOf(out) == token
		}, 10*time.Second, 10*time.Millisecond, "extension in %s should use %s", namespace, token)
	}
	check("tenant-a", initial.TokenEndpoint)
	check("tenant-b", initial.TokenEndpoint)

	refresh := func(cfg *oidcProviderConfig) {
		t.Helper()
		document.Store(cfg)
		h.discoverer.mu.Lock()
		entryCount := len(h.discoverer.entries)
		for _, e := range h.discoverer.entries {
			e.expiry = time.Time{}
		}
		h.discoverer.mu.Unlock()
		require.Equal(t, 1, entryCount, "both namespaces should share one discovery entry")
		h.discoverer.refreshOnce(t.Context())
		require.Eventually(t, func() bool {
			h.discoverer.mu.Lock()
			defer h.discoverer.mu.Unlock()
			return h.discoverer.entries[testKey(idp.URL, nil)].flight == nil
		}, 10*time.Second, 10*time.Millisecond, "refresh should complete")
	}

	updated := &oidcProviderConfig{
		TokenEndpoint:         "https://idp.example.com/new-token",
		AuthorizationEndpoint: "https://idp.example.com/new-auth",
	}
	refresh(updated)
	check("tenant-b", updated.TokenEndpoint)
	check("tenant-a", initial.TokenEndpoint)

	updatedAgain := &oidcProviderConfig{
		TokenEndpoint:         "https://idp.example.com/newer-token",
		AuthorizationEndpoint: "https://idp.example.com/newer-auth",
	}
	refresh(updatedAgain)
	check("tenant-b", updatedAgain.TokenEndpoint)
	check("tenant-a", initial.TokenEndpoint)

	fresh := oauth2Extension("tenant-b", "new-sso", idp.URL)
	fresh.Spec.OAuth2.JWT = &kgateway.OAuth2JWTConfig{AccessToken: &kgateway.OAuth2JWTProcessingConfig{}}
	_, err := h.client.Kgateway().GatewayKgateway().GatewayExtensions("tenant-b").Create(t.Context(), fresh, metav1.CreateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		out := h.get("tenant-b", "new-sso")
		return out != nil && out.Err != nil
	}, 10*time.Second, 10*time.Millisecond, "a new extension must not borrow another extension's old document")
	require.ErrorContains(t, h.get("tenant-b", "new-sso").Err, "jwksURI not specified")

	unavailable.Store(true)
	refresh(updatedAgain)
	check("tenant-b", updatedAgain.TokenEndpoint)
	check("tenant-a", initial.TokenEndpoint)
	unavailable.Store(false)

	refresh(&oidcProviderConfig{})
	check("tenant-b", updatedAgain.TokenEndpoint)
	check("tenant-a", initial.TokenEndpoint)

	recovered := &oidcProviderConfig{
		TokenEndpoint:         "https://idp.example.com/recovered-token",
		AuthorizationEndpoint: "https://idp.example.com/recovered-auth",
		JWKSURI:               "https://idp.example.com/recovered-keys",
	}
	refresh(recovered)
	check("tenant-a", recovered.TokenEndpoint)
	check("tenant-b", recovered.TokenEndpoint)
	require.Eventually(t, func() bool {
		out := h.get("tenant-b", "new-sso")
		return out != nil && out.Err == nil && tokenEndpointOf(out) == recovered.TokenEndpoint
	}, 10*time.Second, 10*time.Millisecond, "the new extension should recover when JWKS discovery succeeds")
}
