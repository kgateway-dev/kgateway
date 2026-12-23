// Package delta serves Envoy's delta (incremental) ADS from kgateway's
// per-client snapshots.
//
// The stream handling is forked from agentgateway's krtxds
// (controller/pkg/syncer/krtxds/xds.go, Apache 2.0), itself derived from Istio's
// pilot/pkg/xds/delta.go. What differs from krtxds:
//
//   - Resources come from the snapshot kgateway already publishes per client,
//     not from per-resource KRT collections. The publish gate, warm withhold
//     and connection fence keep deciding what each client may see; this server
//     only decides what to send. A publish wakes the client's connections, and
//     each sends the resources whose versions differ from what it holds.
//   - Named types (EDS, RDS, SDS) never get removals. A resource the snapshot
//     omits keeps the proxy's last value, as with SotW, where an absent
//     ClusterLoadAssignment keeps the cluster's hosts. Only CDS and LDS, which
//     Envoy subscribes to by wildcard, remove what the snapshot no longer has.
//   - A NACK parks the rejected versions and re-sends them after a backoff,
//     the delta form of the SotW watch policy's NACK rule.
//   - A cluster response that re-defines an EDS cluster also re-sends its
//     endpoints, so the new cluster warms at once (the SotW re-warm rule).
//   - Delta streams are presented to kgateway's SotW-shaped callbacks (client
//     registration, NACK metrics), so they need no delta versions.
//     OnDeltaStreamOpen fires first, so a callback can still refuse delta, then
//     OnStreamOpen, OnStreamRequest and OnStreamClosed, then
//     OnDeltaStreamClosed. Response hooks never fire: a chained callback that
//     tracks responses does not see delta streams.
//
// This is a stage. The SotW rules for NACKs, reconnects and re-defined
// clusters now exist twice: here, and in the SotW watch policy over
// go-control-plane's caches (pkg/kgateway/setup). If delta becomes the default,
// the end state is this server also answering SotW streams with full-state
// responses, retiring the watch policy and the per-type caches.
package delta

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	envoytypes "github.com/envoyproxy/go-control-plane/pkg/cache/types"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	envoyresource "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	xdsserver "github.com/envoyproxy/go-control-plane/pkg/server/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	"github.com/kgateway-dev/kgateway/v2/pkg/metrics"
)

var (
	logger = logging.New("xds/delta")

	deltaResourcesSent = metrics.NewCounter(
		metrics.CounterOpts{
			Subsystem: "envoy_xds",
			Name:      "delta_resources_sent_total",
			Help:      "Resources sent on delta xDS streams, by type",
		}, []string{"type_url"})
	deltaResourcesRemoved = metrics.NewCounter(
		metrics.CounterOpts{
			Subsystem: "envoy_xds",
			Name:      "delta_resources_removed_total",
			Help:      "Resource removals sent on delta xDS streams, by type",
		}, []string{"type_url"})
	deltaNacksParked = metrics.NewCounter(
		metrics.CounterOpts{
			Subsystem: "envoy_xds",
			Name:      "delta_nacks_parked_total",
			Help:      "NACKed delta xDS responses whose resources were held for a backoff instead of re-sent, by type",
		}, []string{"type_url"})
)

// pushOrder is the order a push sends types in: secrets first, so a new
// listener finds them, then make-before-break CDS, EDS, LDS, RDS. It matches
// the SotW publish order.
var pushOrder = []string{
	envoyresource.SecretType,
	envoyresource.ClusterType,
	envoyresource.EndpointType,
	envoyresource.ListenerType,
	envoyresource.RouteType,
}

// NackRetryBase and NackRetryMax bound the delay before a NACKed response is
// re-sent: NackRetryBase doubled per consecutive rejection, capped at
// NackRetryMax. Variables so tests can shorten them.
var (
	NackRetryBase = time.Second
	NackRetryMax  = time.Minute
)

func nackRetryDelay(n int) time.Duration {
	delay := NackRetryBase
	for i := 1; i < n && delay < NackRetryMax; i++ {
		delay *= 2
	}
	return min(delay, NackRetryMax)
}

// initialVersionMarker is the VersionInfo of the SotW-shaped request built for
// a delta stream's first request of a type that carries resource versions the
// proxy held from an earlier stream. Unique-client tracking reads a non-empty
// version with no nonce as a warm reconnect.
const initialVersionMarker = "delta-initial"

// streamIDBase keeps delta stream IDs apart from go-control-plane's, which
// count up from zero; the callbacks key per-stream state on them.
const streamIDBase = int64(1) << 48

// Server implements delta ADS. Register it in place of go-control-plane's
// DeltaAggregatedResources and publish through Cache().
type Server struct {
	cache     envoycache.SnapshotCache
	hasher    envoycache.NodeHash
	callbacks xdsserver.Callbacks
	versions  *versionIndex

	mu    sync.RWMutex
	conns map[string]map[*connection]struct{}

	lastStreamID atomic.Int64
}

// NewServer serves delta streams from cache's snapshots, keyed by hasher.
// callbacks receive each delta stream as if it were SotW: OnStreamOpen,
// OnStreamRequest with a DiscoveryRequest built from the delta request, and
// OnStreamClosed.
func NewServer(cache envoycache.SnapshotCache, hasher envoycache.NodeHash, callbacks xdsserver.Callbacks) *Server {
	s := &Server{
		cache:     cache,
		hasher:    hasher,
		callbacks: callbacks,
		versions:  newVersionIndex(),
		conns:     make(map[string]map[*connection]struct{}),
	}
	s.lastStreamID.Store(streamIDBase)
	return s
}

// Cache returns the cache to publish through: it publishes to the wrapped
// cache, then wakes the node's delta connections.
func (s *Server) Cache() envoycache.SnapshotCache {
	return &notifyingCache{SnapshotCache: s.cache, server: s}
}

type notifyingCache struct {
	envoycache.SnapshotCache
	server *Server
}

func (c *notifyingCache) SetSnapshot(ctx context.Context, node string, snapshot envoycache.ResourceSnapshot) error {
	err := c.SnapshotCache.SetSnapshot(ctx, node, snapshot)
	c.server.versions.prune(node, snapshot)
	c.server.notify(node)
	return err
}

// ClearSnapshot leaves connections alone: with no snapshot there is nothing to
// send, and the next publish is compared with what each connection holds.
func (c *notifyingCache) ClearSnapshot(node string) {
	c.SnapshotCache.ClearSnapshot(node)
	c.server.versions.forget(node)
}

// GetStatusKeys adds nodes with delta connections: go-control-plane tracks
// status only for its own watches, so the admin snapshot listing would miss
// delta-only proxies.
func (c *notifyingCache) GetStatusKeys() []string {
	keys := c.SnapshotCache.GetStatusKeys()
	c.server.mu.RLock()
	defer c.server.mu.RUnlock()
	for key := range c.server.conns {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// GetStatusInfo adds the node's delta connections to the wrapped cache's status.
func (c *notifyingCache) GetStatusInfo(node string) envoycache.StatusInfo {
	var inner envoycache.StatusInfo
	if slices.Contains(c.SnapshotCache.GetStatusKeys(), node) {
		inner = c.SnapshotCache.GetStatusInfo(node)
	}
	d := c.server.status(node)
	switch {
	case d == nil:
		return inner
	case inner == nil:
		return d
	}
	d.inner = inner
	return d
}

// deltaStatus is a node's status across its delta connections, combined with
// the wrapped cache's when the node also has SotW streams.
type deltaStatus struct {
	inner       envoycache.StatusInfo
	node        *envoycorev3.Node
	watches     int
	lastRequest time.Time
}

func (d *deltaStatus) GetNode() *envoycorev3.Node {
	if d.inner != nil {
		return d.inner.GetNode()
	}
	return d.node
}

func (d *deltaStatus) GetNumWatches() int {
	if d.inner != nil {
		return d.inner.GetNumWatches()
	}
	return 0
}

func (d *deltaStatus) GetNumDeltaWatches() int {
	n := d.watches
	if d.inner != nil {
		n += d.inner.GetNumDeltaWatches()
	}
	return n
}

func (d *deltaStatus) GetLastWatchRequestTime() time.Time {
	if d.inner != nil {
		return d.inner.GetLastWatchRequestTime()
	}
	return time.Time{}
}

func (d *deltaStatus) GetLastDeltaWatchRequestTime() time.Time {
	if d.inner != nil {
		if t := d.inner.GetLastDeltaWatchRequestTime(); t.After(d.lastRequest) {
			return t
		}
	}
	return d.lastRequest
}

// status returns node's delta status, or nil with no delta connection.
func (s *Server) status(node string) *deltaStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var d *deltaStatus
	for c := range s.conns[node] {
		if d == nil {
			d = &deltaStatus{node: c.node}
		}
		d.watches += int(c.watchedTypes.Load())
		if t := time.Unix(0, c.lastRequest.Load()); t.After(d.lastRequest) {
			d.lastRequest = t
		}
	}
	return d
}

func (s *Server) notify(node string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for c := range s.conns[node] {
		select {
		case c.pushCh <- struct{}{}:
		default: // a push is already pending; it reads the latest snapshot
		}
	}
}

func (s *Server) addConn(c *connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.conns[c.key]
	if set == nil {
		set = make(map[*connection]struct{})
		s.conns[c.key] = set
	}
	set[c] = struct{}{}
}

func (s *Server) removeConn(c *connection) {
	if c.key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns[c.key], c)
	if len(s.conns[c.key]) == 0 {
		delete(s.conns, c.key)
	}
}

type connection struct {
	id     int64
	peer   string
	ctx    context.Context
	stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesServer

	// node is the first request's node. Envoy omits it on later requests, and
	// the callbacks rewrite its role to the client's cache key.
	node *envoycorev3.Node
	// key is the snapshot cache key, fixed by the first request.
	key string

	reqCh   chan *discoveryv3.DeltaDiscoveryRequest
	errCh   chan error
	pushCh  chan struct{}
	retryCh chan nackRetry

	// For status: read by GetStatusInfo from other goroutines.
	watchedTypes atomic.Int64
	lastRequest  atomic.Int64 // unix nanos

	// Owned by the stream goroutine.
	watched   map[string]*watchedType
	lastNonce uint64
	// rewarmPending holds endpoint names of clusters re-defined before the
	// stream watched EDS: on a new stream Envoy requests CDS first, so a
	// cluster changed while it was away is re-defined before EDS is watched.
	rewarmPending map[string]struct{}
}

type watchedType struct {
	typeURL  string
	wildcard bool
	names    map[string]struct{}
	// sent holds the version the proxy holds or was last sent, per name.
	sent map[string]string
	// force lists names to send even at the version the proxy holds: NACK
	// retries and endpoints of re-defined clusters.
	force map[string]struct{}
	// pending lists responses not yet acknowledged, in send order.
	pending []sentResponse
	// needsResponse is set until the first request of a wildcard type is
	// answered, even with nothing, so Envoy's initialization can complete.
	needsResponse bool
	// rejected counts consecutive rejections of one version per name, for the
	// retry backoff. Delta rejections are per response, so an accepted later
	// response for other names does not reset a name's count.
	rejected map[string]rejection
	// removeAgain lists removals to repeat: a NACKed response's removals of
	// names the snapshot still lacks.
	removeAgain map[string]struct{}
}

type rejection struct {
	version string
	count   int
}

type sentResponse struct {
	nonce   string
	items   map[string]string
	removed []string
}

type nackRetry struct {
	typeURL string
	items   map[string]string
	removed []string
}

// StreamAggregatedResources is not served here: SotW stays on go-control-plane.
func (s *Server) StreamAggregatedResources(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
	return status.Error(codes.Unimplemented, "SotW ADS is served by go-control-plane")
}

// DeltaAggregatedResources implements delta ADS.
func (s *Server) DeltaAggregatedResources(stream discoveryv3.AggregatedDiscoveryService_DeltaAggregatedResourcesServer) error {
	ctx := stream.Context()
	c := &connection{
		id:      s.lastStreamID.Add(1),
		peer:    "0.0.0.0",
		ctx:     ctx,
		stream:  stream,
		reqCh:   make(chan *discoveryv3.DeltaDiscoveryRequest, 1),
		errCh:   make(chan error, 1),
		pushCh:  make(chan struct{}, 1),
		retryCh: make(chan nackRetry, 1),
		watched: make(map[string]*watchedType),
	}
	if p, ok := peer.FromContext(ctx); ok {
		c.peer = p.Addr.String()
	}

	// Like go-control-plane, close even when open fails: the callbacks expect it.
	defer func() {
		s.removeConn(c)
		s.callbacks.OnStreamClosed(c.id, c.node)
		s.callbacks.OnDeltaStreamClosed(c.id, c.node)
	}()
	// OnDeltaStreamOpen first, so a callback that does not support delta
	// streams can refuse them as it would under go-control-plane.
	if err := s.callbacks.OnDeltaStreamOpen(ctx, c.id, envoyresource.AnyType); err != nil {
		return err
	}
	if err := s.callbacks.OnStreamOpen(ctx, c.id, envoyresource.AnyType); err != nil {
		return err
	}

	go c.receive()

	for {
		select {
		case req, ok := <-c.reqCh:
			if !ok {
				return <-c.errCh
			}
			if err := s.processRequest(c, req); err != nil {
				return err
			}
		case <-c.pushCh:
			// No global push limit, unlike krtxds: a push here is a pointer
			// compare per resource plus encoding what changed, and a proxy
			// stalled on flow control would hold a shared slot.
			if err := s.push(c); err != nil {
				return err
			}
		case r := <-c.retryCh:
			if err := s.retry(c, r); err != nil {
				return err
			}
		case <-ctx.Done():
			return nil
		}
	}
}

// receive forwards requests to the stream goroutine. It reports an
// unexpected error on errCh before closing reqCh.
func (c *connection) receive() {
	defer func() {
		close(c.errCh)
		close(c.reqCh)
	}()
	for {
		req, err := c.stream.Recv()
		if err != nil {
			if !errors.Is(err, io.EOF) && status.Code(err) != codes.Canceled {
				logger.Debug("delta stream terminated", "peer", c.peer, "stream", c.id, "error", err)
				c.errCh <- err
			}
			return
		}
		select {
		case c.reqCh <- req:
		case <-c.ctx.Done():
			return
		}
	}
}

func (s *Server) processRequest(c *connection, req *discoveryv3.DeltaDiscoveryRequest) error {
	c.lastRequest.Store(time.Now().UnixNano())
	if c.node == nil {
		if req.GetNode().GetId() == "" {
			return status.Error(codes.InvalidArgument, "missing node information")
		}
		c.node = req.GetNode()
	}
	typeURL := req.GetTypeUrl()
	if typeURL == "" {
		return status.Error(codes.InvalidArgument, "missing type URL")
	}

	w := c.watched[typeURL]
	first := w == nil
	if first {
		w = &watchedType{
			typeURL:     typeURL,
			names:       make(map[string]struct{}),
			sent:        make(map[string]string),
			force:       make(map[string]struct{}),
			rejected:    make(map[string]rejection),
			removeAgain: make(map[string]struct{}),
		}
		c.watched[typeURL] = w
		c.watchedTypes.Store(int64(len(c.watched)))
		if typeURL == envoyresource.EndpointType {
			for name := range c.rewarmPending {
				w.force[name] = struct{}{}
			}
			c.rewarmPending = nil
		}
	}
	subscribed := w.applySubscription(req, first)

	var nacked *sentResponse
	if nonce := req.GetResponseNonce(); nonce != "" {
		nacked = w.settle(nonce, req.GetErrorDetail() != nil)
	}

	if err := s.callbacks.OnStreamRequest(c.id, c.sotwRequest(req, w, first)); err != nil {
		return err
	}

	key := s.hasher.ID(c.node)
	switch c.key {
	case "":
		c.key = key
		s.addConn(c)
		logger.Debug("delta stream connected", "peer", c.peer, "stream", c.id, "key", key)
	case key:
	default:
		return status.Errorf(codes.FailedPrecondition, "xds client key changed from %q to %q", c.key, key)
	}

	if nacked != nil {
		delay := w.reject(nacked)
		deltaNacksParked.Inc(metrics.Label{Name: "type_url", Value: shortType(typeURL)})
		logger.Debug("delta NACK; re-sending after backoff", "key", c.key, "type", typeURL, "resources", len(nacked.items), "removed", len(nacked.removed), "delay", delay)
		retry := nackRetry{typeURL: typeURL, items: nacked.items, removed: nacked.removed}
		time.AfterFunc(delay, func() {
			select {
			case c.retryCh <- retry:
			case <-c.ctx.Done():
			}
		})
	}

	if !first && !subscribed {
		return nil // an ACK, a NACK or an unsubscribe: nothing new to send
	}
	if first && w.wildcard {
		w.needsResponse = true
	}
	snap := s.snapshot(c.key)
	if snap == nil {
		return nil // the first publish wakes the connection
	}
	return s.sendOne(c, w, snap)
}

// applySubscription applies the request's subscription changes and reports
// whether it subscribed to anything new.
func (w *watchedType) applySubscription(req *discoveryv3.DeltaDiscoveryRequest, first bool) bool {
	added := false
	if first {
		// "If the client sends a request but has never explicitly subscribed to
		// any resource names, the server should treat that identically to how it
		// would treat the client having explicitly subscribed to *."
		w.wildcard = len(req.GetResourceNamesSubscribe()) == 0
		// The proxy holds these from an earlier stream; send only what differs.
		for name, version := range req.GetInitialResourceVersions() {
			w.sent[name] = version
			if !w.wildcard {
				w.names[name] = struct{}{}
			}
		}
	}
	for _, name := range req.GetResourceNamesSubscribe() {
		if name == "*" {
			added = added || !w.wildcard
			w.wildcard = true
			continue
		}
		if _, ok := w.names[name]; !ok {
			w.names[name] = struct{}{}
			added = true
		}
	}
	for _, name := range req.GetResourceNamesUnsubscribe() {
		if name == "*" {
			w.wildcard = false
			continue
		}
		delete(w.names, name)
		delete(w.sent, name)
		delete(w.force, name)
		delete(w.rejected, name)
	}
	return added
}

// settle acknowledges the response with nonce and every earlier one. It
// returns the response if the request rejected it. Unknown nonces are ignored.
func (w *watchedType) settle(nonce string, rejected bool) *sentResponse {
	i := slices.IndexFunc(w.pending, func(p sentResponse) bool { return p.nonce == nonce })
	if i < 0 {
		return nil
	}
	resp := w.pending[i]
	w.pending = slices.Clone(w.pending[i+1:])
	if rejected {
		return &resp
	}
	for name := range resp.items {
		delete(w.rejected, name)
	}
	return nil
}

// reject records a NACK of resp and returns the backoff before its re-send:
// the longest of its resources', each doubling per consecutive rejection of
// the same version.
func (w *watchedType) reject(resp *sentResponse) time.Duration {
	n := 1
	for name, version := range resp.items {
		r := w.rejected[name]
		if r.version == version {
			r.count++
		} else {
			r = rejection{version: version, count: 1}
		}
		w.rejected[name] = r
		n = max(n, r.count)
	}
	return nackRetryDelay(n)
}

// sotwRequest presents a delta request to the SotW-shaped callbacks.
func (c *connection) sotwRequest(req *discoveryv3.DeltaDiscoveryRequest, w *watchedType, first bool) *discoveryv3.DiscoveryRequest {
	r := &discoveryv3.DiscoveryRequest{
		Node:          c.node,
		TypeUrl:       req.GetTypeUrl(),
		ResponseNonce: req.GetResponseNonce(),
		ErrorDetail:   req.GetErrorDetail(),
	}
	if !w.wildcard {
		r.ResourceNames = slices.Collect(maps.Keys(w.names))
	}
	if first && req.GetResponseNonce() == "" && len(req.GetInitialResourceVersions()) > 0 {
		r.VersionInfo = initialVersionMarker
	}
	return r
}

// snapshot returns key's published snapshot, or nil before the first publish
// and after a clear, which GetSnapshot reports as an error.
func (s *Server) snapshot(key string) envoycache.ResourceSnapshot {
	snap, err := s.cache.GetSnapshot(key)
	if err != nil {
		return nil
	}
	return snap
}

// push sends every watched type the changes of the node's current snapshot.
func (s *Server) push(c *connection) error {
	if c.key == "" {
		return nil
	}
	snap := s.snapshot(c.key)
	if snap == nil {
		return nil
	}
	for _, w := range c.watchedInOrder() {
		if err := s.send(c, w, snap); err != nil {
			return err
		}
	}
	return nil
}

// watchedInOrder lists the watched types in pushOrder, then any others by
// type URL.
func (c *connection) watchedInOrder() []*watchedType {
	out := make([]*watchedType, 0, len(c.watched))
	for _, typeURL := range pushOrder {
		if w := c.watched[typeURL]; w != nil {
			out = append(out, w)
		}
	}
	var others []string
	for typeURL := range c.watched {
		if !slices.Contains(pushOrder, typeURL) {
			others = append(others, typeURL)
		}
	}
	slices.Sort(others)
	for _, typeURL := range others {
		out = append(out, c.watched[typeURL])
	}
	return out
}

// retry re-sends the NACKed versions the proxy still has not been sent past.
func (s *Server) retry(c *connection, r nackRetry) error {
	w := c.watched[r.typeURL]
	if w == nil {
		return nil
	}
	again := false
	for name, version := range r.items {
		if w.sent[name] == version {
			w.force[name] = struct{}{}
			again = true
		}
	}
	for _, name := range r.removed {
		if _, held := w.sent[name]; !held {
			w.removeAgain[name] = struct{}{}
			again = true
		}
	}
	if !again {
		return nil
	}
	snap := s.snapshot(c.key)
	if snap == nil {
		return nil
	}
	return s.sendOne(c, w, snap)
}

// sendOne sends one type outside a push. After clusters it also sends the
// endpoints that re-defined clusters need (see rewarm); a push does that by
// sending EDS after CDS anyway.
func (s *Server) sendOne(c *connection, w *watchedType, snap envoycache.ResourceSnapshot) error {
	if err := s.send(c, w, snap); err != nil {
		return err
	}
	if eds := c.watched[envoyresource.EndpointType]; w.typeURL == envoyresource.ClusterType && eds != nil && len(eds.force) > 0 {
		return s.send(c, eds, snap)
	}
	return nil
}

// send sends one type's changes: resources whose versions differ from what
// the proxy holds, forced ones, and for wildcard types, removals.
func (s *Server) send(c *connection, w *watchedType, snap envoycache.ResourceSnapshot) error {
	items := snap.GetResourcesAndTTL(w.typeURL)

	var resources []*discoveryv3.Resource
	sent := make(map[string]string)
	var redefined []string
	for name, item := range items {
		if item.Resource == nil {
			continue
		}
		if !w.wildcard {
			if _, ok := w.names[name]; !ok {
				continue
			}
		}
		version, b, err := s.versions.version(c.key, w.typeURL, name, item.Resource)
		if err != nil {
			logger.Error("failed to encode xDS resource; skipping", "type", w.typeURL, "resource", name, "error", err)
			continue
		}
		held, holds := w.sent[name]
		if _, forced := w.force[name]; !forced && held == version {
			continue
		}
		if b == nil {
			if b, err = marshal(item.Resource); err != nil {
				logger.Error("failed to encode xDS resource; skipping", "type", w.typeURL, "resource", name, "error", err)
				continue
			}
		}
		resources = append(resources, &discoveryv3.Resource{
			Name:     name,
			Version:  version,
			Resource: &anypb.Any{TypeUrl: w.typeURL, Value: b},
		})
		sent[name] = version
		if holds && w.typeURL == envoyresource.ClusterType {
			redefined = append(redefined, name)
		}
	}

	var removed []string
	if w.wildcard {
		for name := range w.sent {
			if _, ok := items[name]; !ok {
				removed = append(removed, name)
			}
		}
	}
	for name := range w.removeAgain {
		if _, ok := items[name]; !ok && !slices.Contains(removed, name) {
			removed = append(removed, name)
		}
	}

	if len(resources) == 0 && len(removed) == 0 && !w.needsResponse {
		return nil
	}
	slices.SortFunc(resources, func(a, b *discoveryv3.Resource) int {
		switch {
		case a.GetName() < b.GetName():
			return -1
		case a.GetName() > b.GetName():
			return 1
		}
		return 0
	})
	slices.Sort(removed)

	c.lastNonce++
	nonce := strconv.FormatUint(c.lastNonce, 10)
	resp := &discoveryv3.DeltaDiscoveryResponse{
		TypeUrl:           w.typeURL,
		SystemVersionInfo: snap.GetVersion(w.typeURL),
		Nonce:             nonce,
		Resources:         resources,
		RemovedResources:  removed,
	}
	if err := c.stream.Send(resp); err != nil {
		return err
	}

	for name, version := range sent {
		w.sent[name] = version
		delete(w.force, name)
	}
	for _, name := range removed {
		delete(w.sent, name)
	}
	clear(w.removeAgain)
	w.pending = append(w.pending, sentResponse{nonce: nonce, items: sent, removed: removed})
	w.needsResponse = false
	deltaResourcesSent.Add(float64(len(resources)), metrics.Label{Name: "type_url", Value: shortType(w.typeURL)})
	if len(removed) > 0 {
		deltaResourcesRemoved.Add(float64(len(removed)), metrics.Label{Name: "type_url", Value: shortType(w.typeURL)})
	}
	logger.Debug("delta push", "key", c.key, "stream", c.id, "type", shortType(w.typeURL), "resources", len(resources), "removed", len(removed), "nonce", nonce)

	if len(redefined) > 0 {
		c.rewarm(items, redefined)
	}
	return nil
}

// rewarm marks the endpoints of re-defined EDS clusters for re-sending. Envoy
// builds a re-defined cluster anew and warms it on endpoints, with CDS paused
// until it is warm; the endpoints it holds are unchanged, so nothing else
// would send them. The push that sent the clusters sends EDS next.
func (c *connection) rewarm(clusters map[string]envoytypes.ResourceWithTTL, names []string) {
	eds := c.watched[envoyresource.EndpointType]
	for _, name := range names {
		cluster, ok := clusters[name].Resource.(*envoyclusterv3.Cluster)
		if !ok || cluster.GetType() != envoyclusterv3.Cluster_EDS {
			continue
		}
		endpoints := cluster.GetEdsClusterConfig().GetServiceName()
		if endpoints == "" {
			endpoints = cluster.GetName()
		}
		// Forced even if not subscribed yet: send only covers subscribed names,
		// and Envoy subscribes the new cluster's endpoints next.
		if eds != nil {
			eds.force[endpoints] = struct{}{}
			continue
		}
		if c.rewarmPending == nil {
			c.rewarmPending = make(map[string]struct{})
		}
		c.rewarmPending[endpoints] = struct{}{}
	}
}

func shortType(typeURL string) string {
	switch typeURL {
	case envoyresource.ClusterType:
		return "CDS"
	case envoyresource.EndpointType:
		return "EDS"
	case envoyresource.ListenerType:
		return "LDS"
	case envoyresource.RouteType:
		return "RDS"
	case envoyresource.SecretType:
		return "SDS"
	}
	return "other"
}
