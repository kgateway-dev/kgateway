package proxy_syncer

import (
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoydiscoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	resourcev3 "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
)

// deferredBuild is a build whose routes name a cluster missing from CDS.
func (f *connectionStartFixture) deferredBuild(version string) XdsSnapWrapper {
	wrap := f.build(version)
	wrap.missingReferenced = []string{"lagging"}
	return wrap
}

// subscribe sends the first request for typeURL on sid, at a held version.
func (f *connectionStartFixture) subscribe(t *testing.T, sid int64, typeURL, held string) {
	t.Helper()
	require.NoError(t, f.requestFirst(sid, &envoydiscoveryv3.DiscoveryRequest{
		Node: &envoycorev3.Node{Id: "podname.ns", Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
			xds.RoleKey: structpb.NewStringValue(f.role),
		}}},
		TypeUrl:     typeURL,
		VersionInfo: held,
	}))
}

func (f *connectionStartFixture) isServed() bool {
	_, ok := f.served()
	return ok
}

// firstPublish reports whether a first publish is withheld with its timer
// armed, and whether it is past the budget as a warm withhold.
func (f *connectionStartFixture) firstPublish() (armed, warmWithheld bool) {
	g := f.translator.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.pending[f.role]
	return st != nil && st.timer != nil, st != nil && !st.warmWithheldSince.IsZero()
}

// A warm client's withhold survives a reconnect. The resumed budget can expire
// before the new stream's listener request, the warmth signal, is read: Envoy
// sends clusters first. The client must not be taken for a cold one meanwhile.
func TestReconnectResumesWarmWithholdBeforeListenerRequest(t *testing.T) {
	const budget = 500 * time.Millisecond
	for name, tc := range map[string]struct {
		// departPastBudget disconnects during the warm withhold, otherwise
		// before the budget expires.
		departPastBudget bool
		away             time.Duration
	}{
		"departed while warm withheld":  {departPastBudget: true, away: 10 * time.Millisecond},
		"departed before budget expiry": {away: budget - 100*time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectionStartFixtureWithBudget(t, budget)
			f.translator.gate.warmWithholdBound = time.Hour
			build := f.deferredBuild("v1")
			f.current.Store(&build)

			f.subscribe(t, 1, resourcev3.ClusterType, "held")
			f.subscribe(t, 1, resourcev3.ListenerType, "held")
			if tc.departPastBudget {
				require.Eventually(t, func() bool { _, warm := f.firstPublish(); return warm }, 5*time.Second, time.Millisecond)
			}
			f.closeStream(1)
			time.Sleep(tc.away)

			f.subscribe(t, 2, resourcev3.ClusterType, "held")
			require.Never(t, f.isServed, budget/2, time.Millisecond, "the resumed budget must not publish before warmth is known")
			f.subscribe(t, 2, resourcev3.ListenerType, "held")
			require.Never(t, f.isServed, 2*budget, time.Millisecond, "a warm client stays withheld while a cluster is missing")
		})
	}
}

// A cold proxy that takes over a warm client's key gets its first publish after
// one budget, not the warm withhold bound.
func TestColdProxyIsPublishedAfterResumingWarmWithhold(t *testing.T) {
	const budget = 200 * time.Millisecond
	f := newConnectionStartFixtureWithBudget(t, budget)
	f.translator.gate.warmWithholdBound = time.Hour
	build := f.deferredBuild("v1")
	f.current.Store(&build)

	f.subscribe(t, 1, resourcev3.ListenerType, "held")
	require.Eventually(t, func() bool { _, warm := f.firstPublish(); return warm }, 5*time.Second, time.Millisecond)
	f.closeStream(1)

	f.subscribe(t, 2, resourcev3.ClusterType, "")
	require.Eventually(t, f.isServed, 10*budget, time.Millisecond, "a cold proxy must not wait for the warm withhold bound")
}

// The same when the warm client left before its budget expired. The check at the
// resumed expiry finds a proxy younger than a budget, and must come back when
// that proxy's own budget is over, not a whole budget later.
func TestColdProxyTakingOverEarlyWaitsOneBudget(t *testing.T) {
	const budget = time.Second
	f := newConnectionStartFixtureWithBudget(t, budget)
	f.translator.gate.warmWithholdBound = time.Hour
	build := f.deferredBuild("v1")
	f.current.Store(&build)

	f.subscribe(t, 1, resourcev3.ListenerType, "held")
	time.Sleep(budget / 5)
	f.closeStream(1)

	start := time.Now()
	f.subscribe(t, 2, resourcev3.ClusterType, "")
	require.Eventually(t, f.isServed, 5*budget, time.Millisecond)
	waited := time.Since(start)
	assert.GreaterOrEqual(t, waited, budget)
	assert.Less(t, waited, budget*3/2, "waiting past its own budget means the recheck came a whole budget later")
}

// A first publish at budget expiry ends its episode, so a later connection gets
// a whole budget.
func TestBoundedFirstPublishEndsItsEpisode(t *testing.T) {
	const budget = 300 * time.Millisecond
	f := newConnectionStartFixtureWithBudget(t, budget)
	build := f.deferredBuild("v1")
	f.current.Store(&build)

	f.subscribe(t, 1, resourcev3.ClusterType, "")
	require.Eventually(t, f.isServed, 5*time.Second, time.Millisecond)
	f.closeStream(1)

	start := time.Now()
	f.subscribe(t, 2, resourcev3.ClusterType, "")
	require.Eventually(t, f.isServed, 5*time.Second, time.Millisecond)
	assert.GreaterOrEqual(t, time.Since(start), budget, "the ended episode must not shorten the next one")
}

// The connected-client collection lags admission, so a previous connection's
// departure can be handled after the client is back. It must not end the new
// connection.
func TestLateDepartureDoesNotEndTheNewConnection(t *testing.T) {
	published := func(f *connectionStartFixture) bool {
		g := f.translator.gate
		g.mu.Lock()
		defer g.mu.Unlock()
		_, ok := g.published[f.role]
		return ok
	}

	t.Run("client delete keeps the withheld first publish", func(t *testing.T) {
		f := newConnectionStartFixture(t)
		build := f.deferredBuild("v1")
		f.current.Store(&build)
		f.connect(t, 1)
		f.closeStream(1)
		f.connect(t, 2)

		f.translator.gate.clientDeparted(f.role)
		armed, _ := f.firstPublish()
		assert.True(t, armed, "nothing re-arms the timer until the row changes")
	})

	t.Run("client delete keeps the published connection", func(t *testing.T) {
		f := newConnectionStartFixture(t)
		build := f.build("v1")
		f.current.Store(&build)
		f.connect(t, 1)
		f.closeStream(1)
		f.connect(t, 2)

		f.translator.gate.clientDeparted(f.role)
		assert.True(t, published(f))
	})

	t.Run("row delete keeps the published connection", func(t *testing.T) {
		f := newConnectionStartFixture(t)
		build := f.build("v1")
		f.current.Store(&build)
		f.connect(t, 1)
		f.closeStream(1)
		f.connect(t, 2)

		f.translator.clientSnapshotDeleted(f.role, false)
		assert.True(t, published(f))
	})

	t.Run("a real departure ends the connection", func(t *testing.T) {
		f := newConnectionStartFixture(t)
		build := f.build("v1")
		f.current.Store(&build)
		f.connect(t, 1)
		require.True(t, published(f))
		f.closeStream(1)

		f.translator.gate.clientDeparted(f.role)
		assert.False(t, published(f))
	})
}

// KRT can fold a quick return and second departure into the departure already
// delivered, which was ignored because the client was back. Reclaim then ends
// the connection, or its pending publish would outlive the client.
func TestReclaimEndsAnUnreportedDeparture(t *testing.T) {
	f := newConnectionStartFixture(t)
	build := f.deferredBuild("v1")
	f.current.Store(&build)
	f.connect(t, 1)
	f.closeStream(1)
	f.connect(t, 2)
	f.translator.gate.clientDeparted(f.role) // the first departure, handled late
	f.closeStream(2)

	require.True(t, f.translator.gate.reclaimDeparted(f.cache, f.role, f.state))
	armed, _ := f.firstPublish()
	assert.False(t, armed)
}
