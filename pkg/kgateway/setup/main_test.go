package setup_test

import (
	"os"
	"testing"

	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/proxy_syncer"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/setup"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics"
)

func TestMain(m *testing.M) {
	// These tests drive live in-process ADS servers. Run them with the xDS
	// first-connect grace period disabled (unless the environment explicitly
	// sets one): the delay is a mitigation, not a correctness requirement, so
	// the suite's eventually-consistent assertions must hold against the raw
	// reconnect race the delay merely narrows — running at zero both surfaces
	// bugs the grace period would mask and removes a fixed per-stream second
	// from the suite's runtime. The delay contract itself is pinned by
	// TestFirstConnectDelayGatesFirstRequestPerStream in pkg/krtcollections.
	// The variable is read lazily on first stream connect, so setting it here
	// (after package initialization, before any server runs) is effective.
	if os.Getenv("KGW_XDS_FIRST_CONNECT_DELAY") == "" {
		os.Setenv("KGW_XDS_FIRST_CONNECT_DELAY", "0")
	}
	// Set package-level state once, before any test runs: the envtest tests run
	// in parallel, each with its own controller. UseDetailedUnmarshalling is read
	// by every controller. setup.New installs the global klog and
	// controller-runtime loggers on its first call, and setup.Start installs
	// controller-runtime's metrics registry; done from a test, either write races
	// with another test's controller already reading it. Once these are
	// installed, later SetupLogging calls only reset levels and later SetRegistry
	// calls leave the registry unwritten.
	proxy_syncer.UseDetailedUnmarshalling = true
	st, err := apisettings.BuildSettings()
	if err != nil {
		panic(err)
	}
	setup.SetupLogging(st.LogLevel)
	metrics.SetRegistry(st.EnableBuiltinDefaultMetrics, nil)
	os.Exit(m.Run())
}
