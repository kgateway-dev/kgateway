package delta

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyendpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	envoytypes "github.com/envoyproxy/go-control-plane/pkg/cache/types"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	envoyresource "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	xdsserver "github.com/envoyproxy/go-control-plane/pkg/server/v3"
	"github.com/onsi/gomega"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
)

const testRole = "kgateway-kube-gateway-api~ns~gw"

type adsService struct {
	discoveryv3.UnimplementedAggregatedDiscoveryServiceServer
	srv *Server
}

func (a adsService) DeltaAggregatedResources(stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesServer) error {
	return a.srv.DeltaAggregatedResources(stream)
}

// recordingCallbacks records the SotW-shaped requests the server presents.
type recordingCallbacks struct {
	xdsserver.CallbackFuncs
	mu       sync.Mutex
	requests []*discoveryv3.DiscoveryRequest
	opened   []int64
	closed   []int64
}

func (r *recordingCallbacks) OnStreamOpen(_ context.Context, id int64, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opened = append(r.opened, id)
	return nil
}

func (r *recordingCallbacks) OnStreamRequest(_ int64, req *discoveryv3.DiscoveryRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, proto.Clone(req).(*discoveryv3.DiscoveryRequest))
	return nil
}

func (r *recordingCallbacks) OnStreamClosed(id int64, _ *envoycorev3.Node) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = append(r.closed, id)
}

func (r *recordingCallbacks) requestsOf(typeURL string) []*discoveryv3.DiscoveryRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*discoveryv3.DiscoveryRequest
	for _, req := range r.requests {
		if req.GetTypeUrl() == typeURL {
			out = append(out, req)
		}
	}
	return out
}

type harness struct {
	t         *testing.T
	g         *gomega.WithT
	cache     envoycache.SnapshotCache
	callbacks *recordingCallbacks
	conn      *grpc.ClientConn
	version   int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	inner := envoycache.NewSnapshotCache(false, xds.NewNodeRoleHasher(), nil)
	cb := &recordingCallbacks{}
	srv := NewServer(inner, xds.NewNodeRoleHasher(), cb)

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	discoveryv3.RegisterAggregatedDiscoveryServiceServer(gs, adsService{srv: srv})
	go gs.Serve(lis) //nolint:errcheck // stopped by cleanup
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		gs.Stop()
	})
	return &harness{t: t, g: gomega.NewWithT(t), cache: srv.Cache(), callbacks: cb, conn: conn}
}

type client struct {
	t      *testing.T
	g      *gomega.WithT
	stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesClient
	resps  chan *discoveryv3.DeltaDiscoveryResponse
	first  bool
}

func (h *harness) connect() *client {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	stream, err := discoveryv3.NewAggregatedDiscoveryServiceClient(h.conn).DeltaAggregatedResources(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	c := &client{t: h.t, g: h.g, stream: stream, resps: make(chan *discoveryv3.DeltaDiscoveryResponse, 16), first: true}
	go func() {
		for {
			resp, err := stream.Recv()
			if err != nil {
				close(c.resps)
				return
			}
			c.resps <- resp
		}
	}()
	return c
}

func (c *client) send(req *discoveryv3.DeltaDiscoveryRequest) {
	c.t.Helper()
	if c.first {
		req.Node = &envoycorev3.Node{
			Id: "gw-pod.ns",
			Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
				xds.RoleKey: structpb.NewStringValue(testRole),
			}},
		}
		c.first = false
	}
	if err := c.stream.Send(req); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) subscribe(typeURL string, names ...string) {
	c.t.Helper()
	c.send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: typeURL, ResourceNamesSubscribe: names})
}

func (c *client) ack(resp *discoveryv3.DeltaDiscoveryResponse) {
	c.t.Helper()
	c.send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: resp.GetTypeUrl(), ResponseNonce: resp.GetNonce()})
}

func (c *client) nack(resp *discoveryv3.DeltaDiscoveryResponse) {
	c.t.Helper()
	c.send(&discoveryv3.DeltaDiscoveryRequest{
		TypeUrl:       resp.GetTypeUrl(),
		ResponseNonce: resp.GetNonce(),
		ErrorDetail:   &rpcstatus.Status{Message: "rejected"},
	})
}

func (c *client) recv() *discoveryv3.DeltaDiscoveryResponse {
	c.t.Helper()
	select {
	case resp, ok := <-c.resps:
		if !ok {
			c.t.Fatal("stream closed")
		}
		return resp
	case <-time.After(5 * time.Second):
		c.t.Fatal("no response")
	}
	return nil
}

func (c *client) expectNothing() {
	c.t.Helper()
	select {
	case resp := <-c.resps:
		c.t.Fatalf("unexpected response: type %s, resources %v, removed %v", resp.GetTypeUrl(), names(resp), resp.GetRemovedResources())
	case <-time.After(150 * time.Millisecond):
	}
}

func names(resp *discoveryv3.DeltaDiscoveryResponse) []string {
	var out []string
	for _, r := range resp.GetResources() {
		out = append(out, r.GetName())
	}
	return out
}

func edsCluster(name string, timeout time.Duration) *envoyclusterv3.Cluster {
	return &envoyclusterv3.Cluster{
		Name:                 name,
		ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_EDS},
		EdsClusterConfig: &envoyclusterv3.Cluster_EdsClusterConfig{
			EdsConfig: &envoycorev3.ConfigSource{ConfigSourceSpecifier: &envoycorev3.ConfigSource_Ads{}},
		},
		ConnectTimeout: durationpb.New(timeout),
	}
}

func cla(name string, ports ...uint32) *envoyendpointv3.ClusterLoadAssignment {
	out := &envoyendpointv3.ClusterLoadAssignment{ClusterName: name}
	var lbs []*envoyendpointv3.LbEndpoint
	for _, p := range ports {
		lbs = append(lbs, &envoyendpointv3.LbEndpoint{HostIdentifier: &envoyendpointv3.LbEndpoint_Endpoint{Endpoint: &envoyendpointv3.Endpoint{
			Address: &envoycorev3.Address{Address: &envoycorev3.Address_SocketAddress{SocketAddress: &envoycorev3.SocketAddress{
				Address: "10.0.0.1", PortSpecifier: &envoycorev3.SocketAddress_PortValue{PortValue: p},
			}}},
		}}})
	}
	out.Endpoints = []*envoyendpointv3.LocalityLbEndpoints{{LbEndpoints: lbs}}
	return out
}

func (h *harness) publish(resources map[envoyresource.Type][]envoytypes.Resource) {
	h.t.Helper()
	h.version++
	snap, err := envoycache.NewSnapshot(strconv.Itoa(h.version), resources)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.cache.SetSnapshot(context.Background(), testRole, snap); err != nil {
		h.t.Fatal(err)
	}
}

func TestWildcardSendsOnlyChangesAndRemovals(t *testing.T) {
	h := newHarness(t)
	c := h.connect()
	c.subscribe(envoyresource.ClusterType)
	c.expectNothing() // no snapshot yet

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second), edsCluster("b", time.Second)},
	})
	resp := c.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a", "b"}), "the first publish sends every cluster")
	c.ack(resp)

	// Rebuilt with equal content: new pointers, same versions.
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second), edsCluster("b", time.Second)},
	})
	c.expectNothing()

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", 2*time.Second), edsCluster("b", time.Second)},
	})
	resp = c.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a"}), "only the changed cluster is sent")
	h.g.Expect(resp.GetRemovedResources()).To(gomega.BeEmpty())
	c.ack(resp)

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", 2*time.Second)},
	})
	resp = c.recv()
	h.g.Expect(resp.GetResources()).To(gomega.BeEmpty())
	h.g.Expect(resp.GetRemovedResources()).To(gomega.Equal([]string{"b"}), "a wildcard type removes what the snapshot dropped")
}

func TestWildcardFirstRequestAnsweredEvenWhenEmpty(t *testing.T) {
	h := newHarness(t)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{})
	c := h.connect()
	c.subscribe(envoyresource.ListenerType)
	resp := c.recv()
	h.g.Expect(resp.GetResources()).To(gomega.BeEmpty(), "an empty answer lets Envoy finish initializing")
	h.g.Expect(resp.GetTypeUrl()).To(gomega.Equal(envoyresource.ListenerType))
}

func TestNamedTypesNeverRemove(t *testing.T) {
	h := newHarness(t)
	c := h.connect()
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.EndpointType: {cla("a", 80), cla("other", 80)},
	})
	c.subscribe(envoyresource.EndpointType, "a", "b")
	resp := c.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a"}), "only subscribed names the snapshot has are sent")
	c.ack(resp)

	// The snapshot omits "a": the proxy keeps the hosts it has.
	h.publish(map[envoyresource.Type][]envoytypes.Resource{})
	c.expectNothing()

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.EndpointType: {cla("a", 81), cla("b", 80)},
	})
	resp = c.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a", "b"}))
	h.g.Expect(resp.GetRemovedResources()).To(gomega.BeEmpty())
}

func TestRedefinedClusterResendsEndpoints(t *testing.T) {
	h := newHarness(t)
	c := h.connect()
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType:  {edsCluster("a", time.Second)},
		envoyresource.EndpointType: {cla("a", 80)},
	})
	c.subscribe(envoyresource.ClusterType)
	c.ack(c.recv())
	c.subscribe(envoyresource.EndpointType, "a")
	c.ack(c.recv())

	// Re-define the cluster; its endpoints are unchanged.
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType:  {edsCluster("a", 3*time.Second)},
		envoyresource.EndpointType: {cla("a", 80)},
	})
	cds := c.recv()
	h.g.Expect(cds.GetTypeUrl()).To(gomega.Equal(envoyresource.ClusterType))
	eds := c.recv()
	h.g.Expect(eds.GetTypeUrl()).To(gomega.Equal(envoyresource.EndpointType))
	h.g.Expect(names(eds)).To(gomega.Equal([]string{"a"}), "the re-defined cluster's endpoints follow it so it warms")
}

func TestNackParksThenRetries(t *testing.T) {
	NackRetryBase, NackRetryMax = 200*time.Millisecond, time.Second
	t.Cleanup(func() { NackRetryBase, NackRetryMax = time.Second, time.Minute })

	h := newHarness(t)
	c := h.connect()
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ListenerType: {&envoylistenerv3.Listener{Name: "l"}},
	})
	c.subscribe(envoyresource.ListenerType)
	resp := c.recv()
	c.nack(resp)
	c.expectNothing() // parked: no immediate re-send

	again := c.recv()
	h.g.Expect(names(again)).To(gomega.Equal([]string{"l"}), "the rejected resource is re-sent after the backoff")
	c.ack(again)
	c.expectNothing()
	h.g.Expect(h.callbacks.requestsOf(envoyresource.ListenerType)).To(gomega.ContainElement(
		gomega.WithTransform(func(r *discoveryv3.DiscoveryRequest) string { return r.GetErrorDetail().GetMessage() }, gomega.Equal("rejected"))),
		"the NACK reaches the callbacks for logging and metrics")
}

func TestReconnectSendsOnlyWhatDiffers(t *testing.T) {
	h := newHarness(t)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second), edsCluster("b", time.Second)},
	})
	first := h.connect()
	first.subscribe(envoyresource.ClusterType)
	resp := first.recv()
	held := map[string]string{}
	for _, r := range resp.GetResources() {
		held[r.GetName()] = r.GetVersion()
	}
	first.ack(resp)

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second), edsCluster("c", time.Second)},
	})
	first.ack(first.recv())

	// A new stream reports what the proxy held from before the change.
	second := h.connect()
	second.send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: envoyresource.ClusterType, InitialResourceVersions: held})
	resp = second.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"c"}), "an unchanged held cluster is not re-sent")
	h.g.Expect(resp.GetRemovedResources()).To(gomega.Equal([]string{"b"}))
}

func TestCallbacksSeeSotWShapedRequests(t *testing.T) {
	h := newHarness(t)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{})
	c := h.connect()
	c.send(&discoveryv3.DeltaDiscoveryRequest{
		TypeUrl:                 envoyresource.ListenerType,
		InitialResourceVersions: map[string]string{"l": "1"},
	})
	c.recv()
	c.subscribe(envoyresource.EndpointType, "local")

	h.g.Eventually(func() []*discoveryv3.DiscoveryRequest { return h.callbacks.requestsOf(envoyresource.EndpointType) }).
		Should(gomega.HaveLen(1))
	lds := h.callbacks.requestsOf(envoyresource.ListenerType)
	h.g.Expect(lds).To(gomega.HaveLen(1))
	h.g.Expect(lds[0].GetVersionInfo()).To(gomega.Equal(initialVersionMarker), "a held listener version marks a warm reconnect")
	h.g.Expect(lds[0].GetResponseNonce()).To(gomega.BeEmpty())
	eds := h.callbacks.requestsOf(envoyresource.EndpointType)
	h.g.Expect(eds[0].GetResourceNames()).To(gomega.ConsistOf("local"), "subscribed names are passed for local-cluster detection")
	h.g.Expect(eds[0].GetNode().GetId()).To(gomega.Equal("gw-pod.ns"), "the first request's node is kept for later requests")
}

func TestUnsubscribeThenResubscribeResends(t *testing.T) {
	h := newHarness(t)
	c := h.connect()
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.EndpointType: {cla("a", 80)},
	})
	c.subscribe(envoyresource.EndpointType, "a")
	c.ack(c.recv())

	c.send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: envoyresource.EndpointType, ResourceNamesUnsubscribe: []string{"a"}})
	c.expectNothing()
	c.subscribe(envoyresource.EndpointType, "a")
	resp := c.recv()
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a"}), "a re-subscribed name is sent again: the proxy dropped it")
}

func TestEveryConnectionOfANodeIsPushed(t *testing.T) {
	h := newHarness(t)
	a, b := h.connect(), h.connect()
	a.subscribe(envoyresource.ClusterType)
	b.subscribe(envoyresource.ClusterType)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("x", time.Second)},
	})
	h.g.Expect(names(a.recv())).To(gomega.Equal([]string{"x"}))
	h.g.Expect(names(b.recv())).To(gomega.Equal([]string{"x"}))
}

func TestDeltaOnlyNodesAppearInStatus(t *testing.T) {
	h := newHarness(t)
	c := h.connect()
	c.subscribe(envoyresource.ClusterType)
	h.g.Eventually(h.cache.GetStatusKeys).Should(gomega.ContainElement(testRole), "the admin snapshot listing reads status keys")
	info := h.cache.GetStatusInfo(testRole)
	h.g.Expect(info).NotTo(gomega.BeNil())
	h.g.Expect(info.GetNumDeltaWatches()).To(gomega.Equal(1))
	h.g.Expect(info.GetNode().GetId()).To(gomega.Equal("gw-pod.ns"))
}

func TestReconnectWithRedefinedClusterResendsEndpoints(t *testing.T) {
	h := newHarness(t)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType:  {edsCluster("a", time.Second)},
		envoyresource.EndpointType: {cla("a", 80)},
	})
	first := h.connect()
	first.subscribe(envoyresource.ClusterType)
	cds := first.recv()
	first.ack(cds)
	first.subscribe(envoyresource.EndpointType, "a")
	eds := first.recv()
	first.ack(eds)

	// The cluster changes while the proxy is away; its endpoints do not.
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType:  {edsCluster("a", 3*time.Second)},
		envoyresource.EndpointType: {cla("a", 80)},
	})
	second := h.connect()
	second.send(&discoveryv3.DeltaDiscoveryRequest{
		TypeUrl:                 envoyresource.ClusterType,
		InitialResourceVersions: map[string]string{"a": cds.GetResources()[0].GetVersion()},
	})
	resp := second.recv()
	h.g.Expect(resp.GetTypeUrl()).To(gomega.Equal(envoyresource.ClusterType))
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a"}))
	second.send(&discoveryv3.DeltaDiscoveryRequest{
		TypeUrl:                 envoyresource.EndpointType,
		ResourceNamesSubscribe:  []string{"a"},
		InitialResourceVersions: map[string]string{"a": eds.GetResources()[0].GetVersion()},
	})
	resp = second.recv()
	h.g.Expect(resp.GetTypeUrl()).To(gomega.Equal(envoyresource.EndpointType))
	h.g.Expect(names(resp)).To(gomega.Equal([]string{"a"}), "the re-defined cluster warms on its held endpoints only if they are re-sent")
}

func TestUnrelatedAckDoesNotResetBackoff(t *testing.T) {
	h := newHarness(t)
	w := &watchedType{rejected: map[string]rejection{}}
	bad := &sentResponse{nonce: "1", items: map[string]string{"bad": "v1"}}
	w.pending = []sentResponse{*bad}
	h.g.Expect(w.settle("1", true)).NotTo(gomega.BeNil())
	h.g.Expect(w.reject(bad)).To(gomega.Equal(NackRetryBase))

	// Another resource of the type is sent and accepted.
	w.pending = []sentResponse{{nonce: "2", items: map[string]string{"good": "v1"}}}
	h.g.Expect(w.settle("2", false)).To(gomega.BeNil())

	// The bad version is retried and rejected again: the delay doubles.
	h.g.Expect(w.reject(bad)).To(gomega.Equal(2*NackRetryBase), "an unrelated ACK must not reset the rejected resource's backoff")
	w.pending = []sentResponse{{nonce: "3", items: map[string]string{"bad": "v2"}}}
	h.g.Expect(w.settle("3", false)).To(gomega.BeNil())
	h.g.Expect(w.rejected).NotTo(gomega.HaveKey("bad"), "accepting a resource clears its rejections")
}

func TestNackedRemovalIsRetried(t *testing.T) {
	NackRetryBase, NackRetryMax = 200*time.Millisecond, time.Second
	t.Cleanup(func() { NackRetryBase, NackRetryMax = time.Second, time.Minute })

	h := newHarness(t)
	c := h.connect()
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second), edsCluster("b", time.Second)},
	})
	c.subscribe(envoyresource.ClusterType)
	c.ack(c.recv())

	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType: {edsCluster("a", time.Second)},
	})
	resp := c.recv()
	h.g.Expect(resp.GetRemovedResources()).To(gomega.Equal([]string{"b"}))
	c.nack(resp)
	c.expectNothing()

	again := c.recv()
	h.g.Expect(again.GetRemovedResources()).To(gomega.Equal([]string{"b"}), "a rejected removal is repeated after the backoff")
	c.ack(again)
	c.expectNothing()
}

func TestOtherTypesArePushed(t *testing.T) {
	const typeURL = "type.googleapis.com/envoy.config.core.v3.TypedExtensionConfig"
	h := newHarness(t)
	h.publish(map[envoyresource.Type][]envoytypes.Resource{})
	c := h.connect()
	c.subscribe(typeURL)
	first := c.recv()
	h.g.Expect(first.GetTypeUrl()).To(gomega.Equal(typeURL), "a wildcard subscription is answered, even empty")
	c.ack(first)

	conn := &connection{watched: map[string]*watchedType{
		"type.googleapis.com/z.Other": {typeURL: "type.googleapis.com/z.Other"},
		envoyresource.RouteType:       {typeURL: envoyresource.RouteType},
		envoyresource.ClusterType:     {typeURL: envoyresource.ClusterType},
		"type.googleapis.com/a.Other": {typeURL: "type.googleapis.com/a.Other"},
	}}
	var got []string
	for _, w := range conn.watchedInOrder() {
		got = append(got, w.typeURL)
	}
	h.g.Expect(got).To(gomega.Equal([]string{envoyresource.ClusterType, envoyresource.RouteType, "type.googleapis.com/a.Other", "type.googleapis.com/z.Other"}),
		"a push covers every watched type: known ones in push order, then the rest")
}

func TestConcurrentPublishesAndRequests(t *testing.T) {
	h := newHarness(t)
	var clients []*client
	for range 4 {
		c := h.connect()
		c.subscribe(envoyresource.ClusterType)
		c.subscribe(envoyresource.EndpointType, "a", "b")
		clients = append(clients, c)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			h.cache.SetSnapshot(context.Background(), testRole, mustSnapshot(t, strconv.Itoa(i), map[envoyresource.Type][]envoytypes.Resource{ //nolint:errcheck // checked by the final state
				envoyresource.ClusterType:  {edsCluster("a", time.Duration(i+1)*time.Millisecond), edsCluster("b", time.Second)},
				envoyresource.EndpointType: {cla("a", uint32(80+i%3)), cla("b", 80)},
			}))
		}
	}()
	for _, c := range clients {
		go func(c *client) {
			for resp := range c.resps {
				_ = c.stream.Send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: resp.GetTypeUrl(), ResponseNonce: resp.GetNonce()})
			}
		}(c)
	}
	<-done
	h.publish(map[envoyresource.Type][]envoytypes.Resource{
		envoyresource.ClusterType:  {edsCluster("final", time.Second)},
		envoyresource.EndpointType: {cla("a", 99)},
	})
	h.g.Eventually(func() bool {
		info := h.cache.GetStatusInfo(testRole)
		return info != nil && info.GetNumDeltaWatches() == 8
	}).Should(gomega.BeTrue())
}

func mustSnapshot(t *testing.T, version string, resources map[envoyresource.Type][]envoytypes.Resource) *envoycache.Snapshot {
	t.Helper()
	snap, err := envoycache.NewSnapshot(version, resources)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestDeltaStreamOpenCanRefuse(t *testing.T) {
	g := gomega.NewWithT(t)
	inner := envoycache.NewSnapshotCache(false, xds.NewNodeRoleHasher(), nil)
	closed := make(chan int64, 2)
	cb := xdsserver.CallbackFuncs{
		DeltaStreamOpenFunc: func(context.Context, int64, string) error {
			return errors.New("delta unsupported")
		},
		StreamClosedFunc: func(id int64, _ *envoycorev3.Node) { closed <- id },
	}
	srv := NewServer(inner, xds.NewNodeRoleHasher(), cb)
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	discoveryv3.RegisterAggregatedDiscoveryServiceServer(gs, adsService{srv: srv})
	go gs.Serve(lis) //nolint:errcheck // stopped by cleanup
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	g.Expect(err).NotTo(gomega.HaveOccurred())
	t.Cleanup(func() { conn.Close() })

	stream, err := discoveryv3.NewAggregatedDiscoveryServiceClient(conn).DeltaAggregatedResources(context.Background())
	g.Expect(err).NotTo(gomega.HaveOccurred())
	_, err = stream.Recv()
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delta unsupported")), "a callback refusing delta ends the stream")
	g.Eventually(closed).Should(gomega.Receive(), "close hooks still run")
}
