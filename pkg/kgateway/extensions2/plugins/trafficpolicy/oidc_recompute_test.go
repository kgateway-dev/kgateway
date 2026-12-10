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
