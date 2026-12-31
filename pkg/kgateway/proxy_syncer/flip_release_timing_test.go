package proxy_syncer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	resourcev3 "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A held flip's budget starts once its held snapshot is installed: an install
// slower than the budget must not release the flip as soon as it lands.
func TestFlipRelease_BudgetStartsAfterTheHeldSnapshotIsInstalled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := 200 * time.Millisecond
		cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
		translator := NewProxyTranslator(cache, stubPriorXDS{}, budget, true, clusterScoping{})
		pt := &translator
		t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
		_, flipWrap := flipHoldFixture(t, pt)

		cache.delay.Store(int64(2 * budget))
		pt.syncXds(context.Background(), flipWrap)

		advanceFakeClock(budget - time.Nanosecond)
		require.False(t, snapshotReferencesCluster(servedSnapshot(t, pt), "cluster-new"), "the flip must not be released as soon as its held snapshot is installed")
		advanceFakeClock(time.Nanosecond)
		require.True(t, snapshotReferencesCluster(servedSnapshot(t, pt), "cluster-new"), "the flip is released one budget after the install")
	})
}

// With the budget off, retain blockers for subsequent builds without arming
// a release timer.
func TestFlipHold_WithoutBudgetKeepsBlockersWithoutTimer(t *testing.T) {
	pt := newPublishGateTestTranslator(t, false, 0)
	heldRouteVersion, flipWrap := flipHoldFixture(t, pt)

	pt.syncXds(context.Background(), flipWrap)
	require.Equal(t, heldRouteVersion, servedSnapshot(t, pt).GetVersion(resourcev3.RouteType), "the flip is held")
	pt.gate.mu.Lock()
	defer pt.gate.mu.Unlock()
	pending := pt.gate.pendingFlips[publishGateTestClient]
	require.NotNil(t, pending)
	assert.Equal(t, []string{"cluster-new"}, pending.blocking)
	assert.Nil(t, pending.timer)
}

// A de-reference grace starts once the route update that opens it is
// installed. An installation slower than the grace must not use it up: the
// next build still keeps the old cluster.
func TestDereferenceGraceStartsAfterASlowInstall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		grace := 300 * time.Millisecond
		cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
		translator := NewProxyTranslator(cache, stubPriorXDS{has: true}, time.Hour, true, scopedClustersWithGrace(grace))
		pt := &translator
		t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
		ctx := context.Background()

		pt.syncXds(ctx, routedBuild(t, "v1", "old", "old"))
		cache.delay.Store(int64(2 * grace))
		pt.syncXds(ctx, routedBuild(t, "v2", "new", "new")) // stops naming old, installed slowly
		pt.syncXds(ctx, routedBuild(t, "v3", "new", "new"))
		advanceFakeClock(grace - time.Nanosecond)
		assert.Contains(t, publishedClusterNames(t, pt), "old", "old keeps its grace after the slow installation")
		advanceFakeClock(time.Nanosecond)
		require.NotContains(t, publishedClusterNames(t, pt), "old",
			"old still leaves once its grace closes")
	})
}

// The same for a held flip's release: the grace opens when the released routes
// are installed, not when the release starts.
func TestDereferenceGraceStartsAfterASlowFlipReleaseInstall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget, grace := 100*time.Millisecond, 300*time.Millisecond
		cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
		translator := NewProxyTranslator(cache, stubPriorXDS{has: true}, budget, true, scopedClustersWithGrace(grace))
		pt := &translator
		t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
		ctx := context.Background()

		pt.syncXds(ctx, routedBuild(t, "v1", "old", "old"))
		unready := routedBuild(t, "v2", "new", "new")
		unready.missingEndpointsReferenced = []string{"new"}
		unready.synthesizedEndpoints = []string{"new"}
		pt.syncXds(ctx, unready) // held; the budget releases it
		require.Equal(t, "v1", publishedListenerVersionOf(t, pt), "the flip onto the unready cluster is held")
		cache.delay.Store(int64(2 * grace))
		advanceFakeClock(budget + 2*grace) // the release starts at the budget and installs slowly
		require.Equal(t, "v2", publishedListenerVersionOf(t, pt),
			"the budget releases the flip")
		pt.syncXds(ctx, routedBuild(t, "v3", "new", "new"))
		advanceFakeClock(grace - time.Nanosecond)
		assert.Contains(t, publishedClusterNames(t, pt), "old", "old keeps its grace after the slow installation")
		advanceFakeClock(time.Nanosecond)
		require.NotContains(t, publishedClusterNames(t, pt), "old",
			"old still leaves once its grace closes")
	})
}
