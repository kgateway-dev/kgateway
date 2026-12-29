package proxy_syncer

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	envoycachetypes "github.com/envoyproxy/go-control-plane/pkg/cache/types"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	resourcev3 "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds/delta"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/krtutil"
)

// deltaGateFixture serves a real delta stream through the publication path a
// SotW proxy takes: unique-client callbacks, connection start hooks, the
// publish gate and the connection fence, publishing into the delta server's
// cache.
type deltaGateFixture struct {
	translator ProxyTranslator
	cache      envoycache.SnapshotCache
	conn       *grpc.ClientConn
	role       string
	current    atomic.Pointer[XdsSnapWrapper]
}

type deltaADS struct {
	discoveryv3.UnimplementedAggregatedDiscoveryServiceServer
	srv *delta.Server
}

func (a deltaADS) DeltaAggregatedResources(stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesServer) error {
	return a.srv.DeltaAggregatedResources(stream)
}

func newDeltaGateFixture(t *testing.T) *deltaGateFixture {
	t.Helper()
	t.Setenv("KGW_XDS_FIRST_CONNECT_DELAY", "0s")
	ctx := t.Context()
	cb, uccBuilder, state := krtcollections.NewUniquelyConnectedClients(false)
	uccs := uccBuilder(ctx, krtutil.KrtOptions{}, nil)
	uccs.WaitUntilSynced(ctx.Done())

	hasher := xds.NewNodeRoleHasher()
	inner := newConsistencyCheckingCache(t, envoycache.NewSnapshotCache(true, hasher, nil))
	srv := delta.NewServer(inner, hasher, cb)

	f := &deltaGateFixture{role: wellknown.GatewayApiProxyValue + "~ns~gw"}
	f.cache = srv.Cache()
	f.translator = NewProxyTranslator(f.cache, state, time.Hour, true, clusterScoping{})
	require.True(t, f.translator.registerConnectionStartHooks(ctx, state, func(string) *XdsSnapWrapper { return f.current.Load() }))
	t.Cleanup(func() { f.translator.gate.clientDeparted(f.role) })

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	discoveryv3.RegisterAggregatedDiscoveryServiceServer(gs, deltaADS{srv: srv})
	go gs.Serve(lis) //nolint:errcheck // stopped by cleanup
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() {
		conn.Close()
		gs.Stop()
	})
	f.conn = conn
	return f
}

// publish makes build the client's current row and runs it through the gate,
// as the per-client snapshot collection does.
func (f *deltaGateFixture) publish(ctx context.Context, build XdsSnapWrapper) {
	f.current.Store(&build)
	f.translator.syncXds(ctx, build)
}

// build is a coherent snapshot with one listener whose content names version.
func (f *deltaGateFixture) build(version string) XdsSnapWrapper {
	snap := &envoycache.Snapshot{}
	snap.Resources[envoycachetypes.Listener] = envoycache.NewResources(version, []envoycachetypes.Resource{
		&envoylistenerv3.Listener{Name: "listener", StatPrefix: version},
	})
	return XdsSnapWrapper{snap: snap, proxyKey: f.role}
}

type deltaStream struct {
	t      *testing.T
	stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesClient
	cancel context.CancelFunc
	resps  chan *discoveryv3.DeltaDiscoveryResponse
}

// open starts a stream and subscribes to listeners, reporting held versions.
func (f *deltaGateFixture) open(t *testing.T, held map[string]string) *deltaStream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := discoveryv3.NewAggregatedDiscoveryServiceClient(f.conn).DeltaAggregatedResources(ctx)
	require.NoError(t, err)
	s := &deltaStream{t: t, stream: stream, cancel: cancel, resps: make(chan *discoveryv3.DeltaDiscoveryResponse, 8)}
	go func() {
		defer close(s.resps)
		for {
			resp, err := stream.Recv()
			if err != nil {
				return
			}
			s.resps <- resp
		}
	}()
	require.NoError(t, stream.Send(&discoveryv3.DeltaDiscoveryRequest{
		Node: &envoycorev3.Node{Id: "podname.ns", Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
			xds.RoleKey: structpb.NewStringValue(f.role),
		}}},
		TypeUrl:                 resourcev3.ListenerType,
		InitialResourceVersions: held,
	}))
	return s
}

func (s *deltaStream) listener() *envoylistenerv3.Listener {
	s.t.Helper()
	select {
	case resp, ok := <-s.resps:
		require.True(s.t, ok, "stream closed")
		require.Equal(s.t, resourcev3.ListenerType, resp.GetTypeUrl())
		require.NoError(s.t, s.stream.Send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: resp.GetTypeUrl(), ResponseNonce: resp.GetNonce()}))
		if len(resp.GetResources()) == 0 {
			return nil
		}
		l := &envoylistenerv3.Listener{}
		require.NoError(s.t, resp.GetResources()[0].GetResource().UnmarshalTo(l))
		return l
	case <-time.After(5 * time.Second):
		s.t.Fatal("no response")
	}
	return nil
}

// closeAndWait ends the stream and waits until the server has let it go, so a
// reconnect starts a new connection rather than joining this one.
func (f *deltaGateFixture) closeAndWait(t *testing.T, s *deltaStream) {
	t.Helper()
	s.cancel()
	require.Eventually(t, func() bool {
		return !slices.Contains(f.cache.GetStatusKeys(), f.role)
	}, 5*time.Second, 10*time.Millisecond, "the closed stream should leave")
}

func (s *deltaStream) nothing() {
	s.t.Helper()
	select {
	case resp := <-s.resps:
		s.t.Fatalf("unexpected response: %d resources, removed %v", len(resp.GetResources()), resp.GetRemovedResources())
	case <-time.After(200 * time.Millisecond):
	}
}

// A delta proxy goes through the same publication as a SotW proxy: it is
// served only what the gate publishes, and a reconnect is answered from the
// current build, never from the previous connection's entry.
func TestDeltaProxyIsServedThroughTheGateAndFence(t *testing.T) {
	f := newDeltaGateFixture(t)
	ctx := t.Context()

	first := f.open(t, nil)
	first.nothing() // admitted, but nothing is published yet

	f.publish(ctx, f.build("v1"))
	require.Equal(t, "v1", first.listener().GetStatPrefix(), "the gate's first publish reaches the delta proxy")

	f.publish(ctx, f.build("v2"))
	require.Equal(t, "v2", first.listener().GetStatPrefix(), "a later publish is sent as a change")
	f.publish(ctx, f.build("v2"))
	first.nothing() // an equal publish sends nothing

	// The proxy reconnects holding v2's listener. The fence clears the entry
	// at admission, and the current build is v3.
	f.closeAndWait(t, first)
	v3 := f.build("v3")
	f.current.Store(&v3)
	held := map[string]string{"listener": versionOf(t, f.build("v2"))}
	second := f.open(t, held)
	require.Equal(t, "v3", second.listener().GetStatPrefix(), "the reconnect is answered from the current build")
}

// A reconnect with no current build waits for the gate's first publish; the
// previous connection's entry is never sent.
func TestDeltaReconnectWaitsForTheFirstPublish(t *testing.T) {
	f := newDeltaGateFixture(t)
	ctx := t.Context()

	first := f.open(t, nil)
	f.publish(ctx, f.build("v1"))
	require.Equal(t, "v1", first.listener().GetStatPrefix())
	f.closeAndWait(t, first)

	f.current.Store(nil)
	second := f.open(t, nil)
	second.nothing()
	f.publish(ctx, f.build("v4"))
	require.Equal(t, "v4", second.listener().GetStatPrefix())
}

// versionOf is the delta version of build's listener: what a proxy holding it
// reports on reconnect.
func versionOf(t *testing.T, build XdsSnapWrapper) string {
	t.Helper()
	item := build.snap.GetResourcesAndTTL(resourcev3.ListenerType)["listener"]
	version, err := delta.ResourceVersion(item.Resource)
	require.NoError(t, err)
	return version
}
