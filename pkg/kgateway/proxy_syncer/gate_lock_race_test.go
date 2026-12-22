package proxy_syncer

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	envoycachetypes "github.com/envoyproxy/go-control-plane/pkg/cache/types"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	resourcev3 "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file run on the real clock. Each needs a timer callback
// that has fired and is waiting on the gate lock while the holder sleeps. In a
// synctest bubble that hangs: a goroutine blocked on a sync.Mutex is not durably
// blocked, so the fake clock stops and the holder never wakes. Tests without
// that race belong on the fake clock (advanceFakeClock).

// slowInstallCache delays the next SetSnapshot by delay, standing in for an
// install blocked on a stream. It counts installs and keeps the slow ones. The
// delay applies once: a re-publish the slow install arms (such as an immediate
// prune) can install before the test goroutine runs again, and must not be
// slowed too.
type slowInstallCache struct {
	envoycache.SnapshotCache
	delay    atomic.Int64
	installs atomic.Int64

	mu   sync.Mutex
	slow []envoycache.ResourceSnapshot
}

func (c *slowInstallCache) SetSnapshot(ctx context.Context, node string, snapshot envoycache.ResourceSnapshot) error {
	c.installs.Add(1)
	if delay := time.Duration(c.delay.Swap(0)); delay > 0 {
		c.mu.Lock()
		c.slow = append(c.slow, snapshot)
		c.mu.Unlock()
		time.Sleep(delay)
	}
	return c.SnapshotCache.SetSnapshot(ctx, node, snapshot)
}

// firstSlowInstallClusters returns the clusters of the first snapshot installed
// with a delay.
func (c *slowInstallCache) firstSlowInstallClusters(t *testing.T) map[string]envoycachetypes.ResourceWithTTL {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	require.NotEmpty(t, c.slow, "nothing was installed slowly")
	return c.slow[0].GetResourcesAndTTL(resourcev3.ClusterType)
}

// A first-publish callback that waited on the lock across episodes must not
// publish the next episode early.
func TestFirstPublish_StaleTimerDoesNotPublishLaterEpisode(t *testing.T) {
	budget := 300 * time.Millisecond
	pt := newPublishGateTestTranslator(t, false, budget)
	ctx := context.Background()
	pt.syncXds(ctx, deferredWrapperV("v1"))

	pt.gate.mu.Lock()
	time.Sleep(budget + 100*time.Millisecond) // the first timer fired and waits on the lock
	delete(pt.gate.pending, publishGateTestClient)
	pt.gate.offerColdLocked(ctx, pt.xdsCache, deferredWrapperV("v2"))
	pt.gate.mu.Unlock()

	require.Never(t, func() bool {
		_, ok := publishedListenerVersion(t, pt)
		return ok
	}, budget/2, 10*time.Millisecond, "the earlier episode's timer must not publish the later episode")
	require.Eventually(t, func() bool {
		v, ok := publishedListenerVersion(t, pt)
		return ok && v == "v2"
	}, 2*time.Second, 5*time.Millisecond, "the later episode publishes at its own budget")
}

// An old flip-release callback blocked on the lock must not release a newer
// episode early.
func TestFlipRelease_StaleTimerDoesNotReleaseLaterEpisode(t *testing.T) {
	budget := 300 * time.Millisecond
	pt := newPublishGateTestTranslator(t, false, budget)
	_, flipWrap := flipHoldFixture(t, pt)
	ctx := context.Background()
	published := servedSnapshot(t, pt)
	pt.syncXds(ctx, flipWrap)

	pt.gate.mu.Lock()
	time.Sleep(budget + 100*time.Millisecond) // the first release timer fired and waits on the lock
	require.NoError(t, pt.gate.publishLocked(ctx, pt.xdsCache, publishGateTestClient, published, nil, nil))
	current := pt.gate.connectionSnapshotLocked(pt.xdsCache, publishGateTestClient)
	require.NotNil(t, current)
	flipBlocking := flipBlockingClusters(pt.gate.publishedRefs.get(publishGateTestClient, current), flipWrap, current, nil)
	held, blocking, hashes := resolveDeferredPerCluster(flipWrap, current, flipBlocking, nil, pt.gate.lastPublishedEDSLocked(publishGateTestClient))
	require.NotEmpty(t, blocking)
	require.NoError(t, pt.gate.publishHeldLocked(ctx, pt.xdsCache, flipWrap, held, blocking, nil, 0, hashes))
	pt.gate.mu.Unlock()

	require.Never(t, func() bool {
		return snapshotReferencesCluster(servedSnapshot(t, pt), "cluster-new")
	}, budget/2, 10*time.Millisecond, "the earlier episode's timer must not release the later hold")
	require.Eventually(t, func() bool {
		return snapshotReferencesCluster(servedSnapshot(t, pt), "cluster-new")
	}, 2*time.Second, 5*time.Millisecond, "the later hold releases at its own budget")
}

// With the budget off, an unready flip joining a reference-ahead hold leaves it
// unbounded. A window release that already fired and waits on the gate lock
// while that build publishes must then do nothing.
func TestFlipHold_UnboundedHoldStopsAReleaseAlreadyFiring(t *testing.T) {
	translator := NewProxyTranslator(newTestSnapshotCache(t), stubPriorXDS{has: true}, 0, true,
		scopedClustersWithReferenceAhead(20*time.Millisecond))
	pt := &translator
	t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
	ctx := context.Background()

	pt.syncXds(ctx, routedBuild(t, "v1", "old", "old"))
	pt.syncXds(ctx, routedBuild(t, "v2", "new", "old", "new")) // reference-ahead hold
	require.Equal(t, "v1", publishedListenerVersionOf(t, pt))

	unready := routedBuild(t, "v3", "unready", "old", "new", "unready")
	unready.missingEndpointsReferenced = []string{"unready"}
	unready.synthesizedEndpoints = []string{"unready"}
	pt.gate.mu.Lock()
	time.Sleep(100 * time.Millisecond) // the window's release fires and waits on the lock
	err := pt.gate.resolveDeferredLocked(ctx, pt.xdsCache, unready)
	pt.gate.mu.Unlock()
	require.NoError(t, err)

	require.Never(t, func() bool { return publishedListenerVersionOf(t, pt) != "v1" }, 300*time.Millisecond, 10*time.Millisecond,
		"with the budget off, the flip onto the unready cluster stays held")
}

// An installation that crosses an open window's deadline leaves that
// deadline's prune queued on the gate lock. The prune must re-publish the build
// just installed, not the older one it was armed with.
func TestDereferencePruneQueuedDuringASlowInstallKeepsTheNewerBuild(t *testing.T) {
	grace := 200 * time.Millisecond
	cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
	translator := NewProxyTranslator(cache, stubPriorXDS{has: true}, time.Hour, true, scopedClustersWithGrace(grace))
	pt := &translator
	t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
	ctx := context.Background()

	pt.syncXds(ctx, routedBuild(t, "v1", "old", "old"))
	pt.syncXds(ctx, routedBuild(t, "v2", "new", "new")) // old's window opens; its prune is armed with v2
	time.Sleep(grace / 2)
	cache.delay.Store(int64(grace))
	pt.syncXds(ctx, routedBuild(t, "v3", "new", "new")) // still keeps old, and installs past its deadline
	require.Contains(t, cache.firstSlowInstallClusters(t), "old", "v3 must begin inside old's window, or its prune runs before v3")

	require.Eventually(t, func() bool { return !slices.Contains(publishedClusterNames(t, pt), "old") }, 2*time.Second, 5*time.Millisecond,
		"old's prune runs")
	assert.Equal(t, "v3", publishedListenerVersionOf(t, pt), "the prune re-publishes the newer build, not the one it was armed with")
}

// A window that closes during an installation must not wait for a later
// window: re-arming the prune for b would cancel a's, keeping a published
// until b's window closes.
func TestDereferenceWindowClosingDuringASlowInstallIsNotExtendedByALaterOne(t *testing.T) {
	grace := 300 * time.Millisecond
	cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
	translator := NewProxyTranslator(cache, stubPriorXDS{has: true}, time.Hour, true, scopedClustersWithGrace(grace))
	pt := &translator
	t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
	ctx := context.Background()

	pt.syncXds(ctx, routedBuild(t, "v1", "c", "a", "b", "c"))
	pt.syncXds(ctx, routedBuild(t, "v2", "c", "b", "c")) // a's window opens
	time.Sleep(grace / 2)
	cache.delay.Store(int64(grace))
	pt.syncXds(ctx, routedBuild(t, "v3", "c", "c")) // b's window opens; a's closes during the installation
	require.Contains(t, cache.firstSlowInstallClusters(t), "a", "v3 must begin inside a's window, or a's prune runs before v3")

	require.Eventually(t, func() bool { return !slices.Contains(publishedClusterNames(t, pt), "a") }, grace/2, 5*time.Millisecond,
		"a leaves once the installation lands, not when b's window closes")
	assert.Contains(t, publishedClusterNames(t, pt), "b", "b keeps its window")
	assert.Equal(t, "v3", publishedListenerVersionOf(t, pt))
	require.Eventually(t, func() bool { return !slices.Contains(publishedClusterNames(t, pt), "b") }, 2*time.Second, 5*time.Millisecond,
		"b still leaves once its window closes")
}

// The same during a reference-ahead hold, which keeps the expired cluster
// until it releases: the prune for a window that closed during the
// installation runs once, not on every publish it makes.
func TestDereferenceWindowClosingDuringASlowHeldInstallIsPrunedOnce(t *testing.T) {
	grace := 300 * time.Millisecond
	scoping := scopedClustersWithReferenceAhead(time.Hour)
	scoping.dereferenceGrace = grace
	cache := &slowInstallCache{SnapshotCache: newTestSnapshotCache(t)}
	translator := NewProxyTranslator(cache, stubPriorXDS{has: true}, time.Hour, true, scoping)
	pt := &translator
	t.Cleanup(func() { pt.gate.clientDeparted(publishGateTestClient) })
	ctx := context.Background()

	pt.syncXds(ctx, routedBuild(t, "v1", "c", "a", "c"))
	pt.syncXds(ctx, routedBuild(t, "v2", "c", "c")) // a's window opens
	time.Sleep(grace / 2)
	cache.delay.Store(int64(grace))
	pt.syncXds(ctx, routedBuild(t, "v3", "n", "c", "n")) // held for n; a's window closes during the installation
	require.Contains(t, cache.firstSlowInstallClusters(t), "a", "v3 must begin inside a's window, or a's prune runs before v3")
	installed := cache.installs.Load()

	time.Sleep(grace)
	assert.LessOrEqual(t, cache.installs.Load()-installed, int64(1), "the prune runs once")
	assert.Equal(t, "v2", publishedListenerVersionOf(t, pt), "the retarget is still held")
	assert.Contains(t, publishedClusterNames(t, pt), "a", "the hold keeps a until it releases")
}
