package trafficpolicy

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/mitchellh/hashstructure"
	"istio.io/istio/pkg/kube/krt"
	"k8s.io/utils/ptr"

	kgwv1a1 "github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/collections"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	wellKnownOpenIDConfPath = "/.well-known/openid-configuration"
	userAgent               = "kgateway/oidc-discovery"
	oidcAcceptedContentType = "application/json"

	// defaultOIDCCacheRefreshInterval is how long a successful discovery is served from the
	// cache before it is re-discovered. The OpenID provider configuration is not expected to
	// change frequently, so caching it for a longer duration prevents excessive network calls.
	// It also caps the backoff applied to repeated failures.
	defaultOIDCCacheRefreshInterval = 5 * time.Minute

	// defaultOIDCFailureRetryInterval is the base interval after which a failed discovery is
	// retried. It is much shorter than the success interval so that a provider which was
	// unreachable when kgateway started, or which was down during a provider outage, is picked
	// up quickly rather than leaving the policy broken until restart. Consecutive failures back
	// off exponentially from here, capped at defaultOIDCCacheRefreshInterval.
	defaultOIDCFailureRetryInterval = 30 * time.Second

	// oidcDiscoveryHTTPTimeout bounds a single discovery request.
	oidcDiscoveryHTTPTimeout = 30 * time.Second

	// firstDiscoveryTimeout bounds the first discovery of an issuer, and the wait at startup for
	// the issuers of the initial state. Until a first discovery completes, an extension with no
	// previous config to serve carries a pending error, so it is deliberately tight: the
	// refresh loop retries a failure, so giving up quickly costs only a short-lived error on
	// the policy rather than a lost configuration.
	firstDiscoveryTimeout = 10 * time.Second

	// backgroundDiscoveryTimeout bounds a re-discovery by the refresh loop. It can afford to be
	// more generous than the first-discovery budget, since the cached outcome keeps being
	// served meanwhile.
	backgroundDiscoveryTimeout = 30 * time.Second

	// maxDiscoveriesInFlight bounds the discoveries, first or refresh, running at once.
	maxDiscoveriesInFlight = 16

	// maxDiscoveriesInFlightPerNamespace bounds the discoveries running at once on behalf of
	// the GatewayExtensions of one namespace. The issuer URI is arbitrary user input, so
	// without it whoever can write GatewayExtensions in one namespace decides how many
	// connections the controller holds open, and can take every slot of
	// maxDiscoveriesInFlight from the other namespaces.
	maxDiscoveriesInFlightPerNamespace = 4
)

// errOIDCDiscoveryPending is the error of an extension whose issuer has no discovered outcome
// yet: its first discovery is in flight, or is waiting for a discovery slot. It is transient:
// the outcome is published as soon as the discovery completes.
var errOIDCDiscoveryPending = errors.New("OpenID provider config discovery pending")

// discoveryKey identifies a cache entry: an issuer plus the trust material used to reach it,
// so a config discovered under one CA is never served for another.
type discoveryKey struct {
	issuerURI string
	// tlsDigest is the digest of the trust configuration, empty for the system trust store.
	tlsDigest string
}

// tlsDigest identifies a trust configuration for cache keying. The system trust store
// digests to the empty string.
func tlsDigest(v *ir.UpstreamTLSValidation) string {
	if v == nil || v.CAPEM == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(v.CAPEM))
	return hex.EncodeToString(sum[:])
}

// tlsClientConfig builds the TLS config for a discovery client; nil means the system trust
// store. A CA bundle extends the system roots rather than replacing them, since the issuer
// URL and the backend are not necessarily the same server.
func tlsClientConfig(v *ir.UpstreamTLSValidation) (*tls.Config, error) {
	if v == nil || v.CAPEM == "" {
		return nil, nil
	}

	pool, err := x509.SystemCertPool()
	if err != nil {
		// No system roots to extend; the policy's bundle is all there is to trust.
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM([]byte(v.CAPEM)) {
		return nil, errors.New("no valid certificate found in the CA bundle configured for the issuer backend")
	}
	// ServerName is left unset: the client authenticates the issuer URL's own host.
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// discoveryClients memoizes an http.Client per distinct trust configuration.
type discoveryClients struct {
	mu      sync.Mutex
	clients map[string]*http.Client
}

func (c *discoveryClients) get(digest string, v *ir.UpstreamTLSValidation) (*http.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if client, ok := c.clients[digest]; ok {
		return client, nil
	}
	tlsCfg, err := tlsClientConfig(v)
	if err != nil {
		return nil, err
	}
	// Every client owns its transport, so that drop closing its idle connections cannot
	// affect anything else sharing http.DefaultTransport.
	transport := newDiscoveryTransport()
	transport.TLSClientConfig = tlsCfg
	client := &http.Client{Timeout: oidcDiscoveryHTTPTimeout, Transport: transport}
	if c.clients == nil {
		c.clients = map[string]*http.Client{}
	}
	c.clients[digest] = client
	return client, nil
}

// newDiscoveryTransport returns a copy of http.DefaultTransport, keeping its proxy and timeout
// defaults, or a transport with the same proxy behavior if DefaultTransport has been replaced,
// whose connections live no longer than the request they were dialed for.
//
// http.Transport detaches a dial from its request's cancellation, so that a later request can
// use the connection, and a TLS handshake with a host that never answers then outlives the
// discovery that gave up on it by up to TLSHandshakeTimeout. The issuer is user input, so that
// would let whoever writes GatewayExtensions hold more connections open than they have
// discovery slots. Dials here follow the context of the request that caused them, passed along
// as a value since values survive the detach, and the connection is closed when it ends.
// Keep-alives are off so that no connection is shared between discoveries: discovery is too
// infrequent to gain from reuse.
func newDiscoveryTransport() *http.Transport {
	var t *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		t = def.Clone()
	} else {
		t = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		ctx := dialCtx //nolint:contextcheck // deliberately the request's context, not the detached dial's; see above.
		if requestCtx, ok := dialCtx.Value(discoveryRequestContextKey{}).(context.Context); ok {
			ctx = requestCtx
		}
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		context.AfterFunc(ctx, func() { conn.Close() })
		return conn, nil
	}
	t.DisableKeepAlives = true
	return t
}

// discoveryRequestContextKey carries a discovery request's own context to the transport's dial.
type discoveryRequestContextKey struct{}

// drop closes and forgets the client for digest, once no cached entry uses that trust
// configuration, so that a rotating CA does not leak a connection pool per rotation.
func (c *discoveryClients) drop(digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if client, ok := c.clients[digest]; ok {
		client.CloseIdleConnections()
		delete(c.clients, digest)
	}
}

// oidcProviderConfig maps the OpenID provider config response.
// Refer to https://openid.net/specs/openid-connect-discovery-1_0.html#ProviderConfigurationResponse for more details.
type oidcProviderConfig struct {
	TokenEndpoint         string  `json:"token_endpoint"`
	AuthorizationEndpoint string  `json:"authorization_endpoint"`
	EndSessionEndpoint    *string `json:"end_session_endpoint,omitempty"`
	JWKSURI               string  `json:"jwks_uri"`
}

// equals reports whether two provider configs would produce the same Envoy configuration.
// EndSessionEndpoint is compared by dereferenced value because an unset and an empty
// end_session_endpoint are treated identically by buildOAuth2ProviderConfig.
func (c *oidcProviderConfig) equals(other *oidcProviderConfig) bool {
	if c == nil || other == nil {
		return c == nil && other == nil
	}
	return c.TokenEndpoint == other.TokenEndpoint &&
		c.AuthorizationEndpoint == other.AuthorizationEndpoint &&
		ptr.Deref(c.EndSessionEndpoint, "") == ptr.Deref(other.EndSessionEndpoint, "") &&
		c.JWKSURI == other.JWKSURI
}

// oidcDiscoveryResult is a discovery outcome. Failures are kept alongside successes so that a
// provider already known to be unreachable is retried on the refresh loop's backoff rather than
// every time something re-translates.
//
// err is only ever set for an issuer that has never been discovered successfully: once there is
// a config to serve, a failed refresh keeps serving it rather than withdrawing it.
type oidcDiscoveryResult struct {
	cfg *oidcProviderConfig
	err error
	// expiry is when the refresh loop becomes eligible to re-discover this entry.
	expiry time.Time
	// failures counts consecutive failed discoveries, and drives the retry backoff.
	failures int
}

// discoveryTarget is what a GatewayExtension that relies on discovery reads: the cache entry for
// its issuer and the trust material its backend's BackendTLSPolicy supplies. It is the input the
// discoverer works from.
type discoveryTarget struct {
	ext          string
	namespace    string
	key          discoveryKey
	discoveryURL string
	// +noKrtEquals covered by key.tlsDigest
	tls *ir.UpstreamTLSValidation
	// restOfSpec hashes the extension's OAuth2 spec but for its issuer URI, together with the
	// client secret it references, or is 0 if they could not be hashed. It tells an edit of the
	// issuer alone from any other change to what the extension's config is built from.
	restOfSpec uint64
}

// resolveDiscoveryTarget resolves the target of ext, whose issuer backend is backend and whose
// client secret is clientSecret, nil if it does not resolve. Both newOIDCDiscoveryTargets and
// buildOAuth2ProviderConfig resolve through it, so they agree on the target of every extension.
func resolveDiscoveryTarget(ext ir.GatewayExtension, backend *ir.BackendObjectIR, clientSecret []byte) (discoveryTarget, error) {
	tlsValidation, err := upstreamTLSValidationForBackend(backend)
	if err != nil {
		return discoveryTarget{}, err
	}
	issuerURI := *ext.OAuth2.IssuerURI
	discoveryURL, err := oidcDiscoveryURL(issuerURI)
	if err != nil {
		return discoveryTarget{}, err
	}
	spec := ext.OAuth2.DeepCopy()
	spec.IssuerURI = nil
	// The secret is rotated under the same reference, so the spec alone does not show it changed.
	restOfSpecHash, err := hashstructure.Hash(struct {
		Spec         *kgwv1a1.OAuth2Provider
		ClientSecret [sha256.Size]byte
	}{Spec: spec, ClientSecret: sha256.Sum256(clientSecret)}, nil)
	if err != nil {
		// Never carried across an issuer change: see publishLocked.
		restOfSpecHash = 0
	}
	return discoveryTarget{
		ext:          ext.ResourceName(),
		namespace:    ext.Namespace,
		key:          discoveryKey{issuerURI: issuerURI, tlsDigest: tlsDigest(tlsValidation)},
		discoveryURL: discoveryURL,
		tls:          tlsValidation,
		restOfSpec:   restOfSpecHash,
	}, nil
}

// reuses reports whether an extension whose target is t builds from s, the state published for
// it. That is the outcome of t's own entry, or while t's entry has none yet, a document
// discovered for the extension's previous issuer, if the issuer URI is all that changed since:
// same trust material, same everything else in the spec. The translation reads the current spec
// as always, so the extension's references and credentials stay checked, and it builds the same
// config as before the edit, rather than rejecting every TrafficPolicy using it for a round trip
// to the new provider. Any other edit gets the pending error, so that one provider's endpoints
// are never paired with another's settings.
func (t discoveryTarget) reuses(s *oidcDiscoveryState) bool {
	switch {
	case s == nil:
		return false
	case s.key != t.key:
		// The discoverer has not caught up with this target yet.
		return t.sameButIssuer(s)
	default:
		return s.fromKey == t.key || t.sameButIssuer(s)
	}
}

func (t discoveryTarget) sameButIssuer(s *oidcDiscoveryState) bool {
	return s.cfg != nil && s.fromKey.tlsDigest == t.key.tlsDigest && t.restOfSpec != 0 && s.restOfSpec == t.restOfSpec
}

func (t discoveryTarget) ResourceName() string {
	return t.ext
}

func (t discoveryTarget) Equals(other discoveryTarget) bool {
	return t.ext == other.ext &&
		t.namespace == other.namespace &&
		t.key == other.key &&
		t.discoveryURL == other.discoveryURL &&
		t.restOfSpec == other.restOfSpec
}

// oidcDiscoveryState is what the discoverer publishes for an extension: the outcome of the entry
// at key it reads, or while that entry has none, a pending error, or the document of the
// extension's previous entry fromKey, kept as discoveryTarget.reuses allows. A translation only
// builds from a state its target reuses.
type oidcDiscoveryState struct {
	ext string
	key discoveryKey
	// fromKey is the entry cfg and err were discovered from.
	fromKey discoveryKey
	// restOfSpec is that of the target cfg was published for.
	restOfSpec uint64
	cfg        *oidcProviderConfig
	err        error
}

func (s oidcDiscoveryState) ResourceName() string {
	return s.ext
}

// Equals compares errors by message, matching how TrafficPolicyGatewayExtensionIR compares its
// Err field, so a retry that keeps failing the same way does not churn krt.
func (s oidcDiscoveryState) Equals(other oidcDiscoveryState) bool {
	return s.ext == other.ext &&
		s.key == other.key &&
		s.fromKey == other.fromKey &&
		s.restOfSpec == other.restOfSpec &&
		s.cfg.equals(other.cfg) &&
		errorMessagesEqual(s.err, other.err)
}

func errorMessagesEqual(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Error() == b.Error()
}

// pendingDiscoveryErr is the error of an extension waiting for the discovery at discoveryURL.
func pendingDiscoveryErr(discoveryURL, detail string) error {
	if detail != "" {
		return fmt.Errorf("%w for %s: %s", errOIDCDiscoveryPending, redactURL(discoveryURL), detail)
	}
	return fmt.Errorf("%w for %s", errOIDCDiscoveryPending, redactURL(discoveryURL))
}

// discoveryEntry is the cached discovery of one key, shared by every extension reading it.
type discoveryEntry struct {
	oidcDiscoveryResult
	discoveryURL string
	tls          *ir.UpstreamTLSValidation
	// exts maps the extensions reading this entry to their targets. A discovery of the entry can
	// be charged to any of their namespaces. The entry lives exactly as long as this is not empty.
	exts map[string]discoveryTarget
	// queued is set while the entry waits for a discovery slot.
	queued bool
	// flight is the discovery of this entry in progress, if any. Only that discovery may
	// store its outcome, and only while the entry still names it, so an entry pruned or
	// replaced meanwhile is never overwritten or resurrected.
	flight *discoveryFlight
}

// settled reports whether the entry's first discovery has completed. discover never returns a
// nil config without an error: it reports a null document as one.
func (e *discoveryEntry) settled() bool {
	return e.cfg != nil || e.err != nil
}

// discoveryFlight is a discovery in progress. It holds one of maxInFlight slots, charged to
// namespace, until it ends.
type discoveryFlight struct {
	namespace string
	cancel    context.CancelFunc
}

// oidcProviderConfigDiscoverer discovers the OpenID provider config of every issuer a
// GatewayExtension relies on, off the krt queues, and publishes the outcome per extension as
// a krt collection.
//
// The GatewayExtension transform only reads that collection, so translation never waits on the
// network. Discoveries run on their own goroutines, a bounded number at a time and a smaller
// bound per namespace: the issuer URI is arbitrary user input, so otherwise whoever can write
// GatewayExtensions in one namespace would decide how many connections the controller holds
// open, and could keep every other namespace's discoveries waiting.
type oidcProviderConfigDiscoverer struct {
	// targets are what the GatewayExtensions read, which drive what is discovered.
	targets krt.Collection[discoveryTarget]
	// states is what the GatewayExtension transform reads. It syncs once run() has discovered
	// the entries of the initial state, so a restarted control plane publishes discovered
	// configs in its first snapshot rather than a pending error per extension.
	states       krt.StaticCollection[oidcDiscoveryState]
	statesSynced *onceSyncer

	cacheRefreshInterval    time.Duration
	failureRetryInterval    time.Duration
	firstDiscoveryTimeout   time.Duration
	maxInFlight             int
	maxInFlightPerNamespace int

	// mu guards everything below, and serializes the updates to states.
	mu      sync.Mutex
	entries map[discoveryKey]*discoveryEntry
	// waiting are the entries queued for a slot, oldest first. Entries dropped or started
	// since are skipped lazily.
	waiting             []discoveryKey
	inFlight            int
	inFlightByNamespace map[string]int
	// flightEnded is signalled whenever a discovery ends, for warmUp.
	flightEnded chan struct{}

	// clients holds one http.Client per distinct trust configuration of a cached entry.
	clients discoveryClients
}

// newOIDCDiscoveryTargets returns the discovery target of every GatewayExtension that relies on
// discovery and resolves. One that does not resolve has none: its translation reports why.
//
// The plugins are built before CommonCollections.InitPlugins sets BackendIndex, so it is read
// when a target is resolved, not here.
func newOIDCDiscoveryTargets(
	commoncol *collections.CommonCollections,
	opts ...krt.CollectionOption,
) krt.Collection[discoveryTarget] {
	return krt.NewCollection(commoncol.GatewayExtensions, func(krtctx krt.HandlerContext, ext ir.GatewayExtension) *discoveryTarget {
		if !oidcDiscoveryRequired(ext.OAuth2) {
			return nil
		}
		backend, err := resolveOAuth2Backend(krtctx, commoncol.BackendIndex, ext)
		if err != nil {
			return nil
		}
		// An unresolved secret is reported by the translation; it still has a target.
		clientSecret, _ := resolveOAuth2ClientSecret(krtctx, commoncol.Secrets, ext)
		t, err := resolveDiscoveryTarget(ext, backend, clientSecret)
		if err != nil {
			// The extension's translation reports it.
			return nil
		}
		return &t
	}, opts...)
}

// newOIDCProviderConfigDiscoverer returns a discoverer for targets. Callers must start run() for
// anything to be discovered, and for states to sync.
func newOIDCProviderConfigDiscoverer(targets krt.Collection[discoveryTarget], opts ...krt.CollectionOption) *oidcProviderConfigDiscoverer {
	synced := newOnceSyncer()
	return &oidcProviderConfigDiscoverer{
		targets:                 targets,
		states:                  krt.NewMutableCollection[oidcDiscoveryState](synced, nil, opts...),
		statesSynced:            synced,
		cacheRefreshInterval:    defaultOIDCCacheRefreshInterval,
		failureRetryInterval:    defaultOIDCFailureRetryInterval,
		firstDiscoveryTimeout:   firstDiscoveryTimeout,
		maxInFlight:             maxDiscoveriesInFlight,
		maxInFlightPerNamespace: maxDiscoveriesInFlightPerNamespace,
		entries:                 map[discoveryKey]*discoveryEntry{},
		inFlightByNamespace:     map[string]int{},
		flightEnded:             make(chan struct{}, 1),
	}
}

// oidcDiscoveryRequired reports whether an extension relies on OpenID discovery: it names an
// issuer and leaves at least one endpoint for the well-known document to supply.
//
// This is the single definition of "this extension reads a discovered config". It is shared by
// buildOAuth2ProviderConfig and newOIDCDiscoveryTargets so the two cannot drift: a target set
// wider than this polls issuers nobody reads, and one narrower leaves an extension pending
// forever.
func oidcDiscoveryRequired(in *kgwv1a1.OAuth2Provider) bool {
	if in == nil || in.IssuerURI == nil {
		return false
	}
	return in.TokenEndpoint == nil ||
		in.AuthorizationEndpoint == nil ||
		in.EndSessionEndpoint == nil ||
		(in.JWT != nil && in.JWT.JWKSURI == nil)
}

// state returns the published discovery state of extName, registering the calling transform as
// depending on it. A nil result means the discoverer has no target for the extension.
func (o *oidcProviderConfigDiscoverer) state(krtctx krt.HandlerContext, extName string) *oidcDiscoveryState {
	return krt.FetchOne(krtctx, o.states.AsCollection(), krt.FilterKey(extName))
}

// run follows the targets, discovers the entries of the initial state and marks states synced,
// then periodically re-discovers every cached entry. Successful entries are refreshed on
// cacheRefreshInterval; failed entries are retried on failureRetryInterval, backing off on
// consecutive failures.
func (o *oidcProviderConfigDiscoverer) run(ctx context.Context) {
	if !o.start(ctx) {
		return
	}
	o.refreshLoop(ctx)
}

// refreshLoop calls refreshOnce periodically until ctx is done.
func (o *oidcProviderConfigDiscoverer) refreshLoop(ctx context.Context) {
	// Tick at half the retry interval so an entry expiring just after a tick is not delayed by
	// a full extra period. time.NewTicker panics on a non-positive interval, so clamp.
	interval := o.failureRetryInterval / 2
	if interval <= 0 {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Guard against the race where both ctx.Done() and ticker.C are
			// ready simultaneously and the scheduler picks ticker.C first.
			if ctx.Err() != nil {
				return
			}
			o.refreshOnce(ctx)
		}
	}
}

// start follows the targets until ctx is done, and returns once states has synced, or false if
// ctx was done first.
func (o *oidcProviderConfigDiscoverer) start(ctx context.Context) bool {
	reg := o.targets.RegisterBatch(func(events []krt.Event[discoveryTarget]) {
		o.onTargets(ctx, events)
	}, true)
	go func() {
		<-ctx.Done()
		reg.UnregisterHandler()
	}()
	if !reg.WaitUntilSynced(ctx.Done()) {
		return false
	}
	o.warmUp(ctx)
	return ctx.Err() == nil
}

// warmUp waits for the discoveries of the initial entries, then marks states synced. Until
// then every GatewayExtension that relies on discovery waits to be translated, so the wait is
// bounded by one firstDiscoveryTimeout for all entries together: a namespace naming any number
// of silent issuers delays startup by that much at most. Whatever is still pending when the
// wait ends completes in the background.
func (o *oidcProviderConfigDiscoverer) warmUp(ctx context.Context) {
	defer o.statesSynced.markSynced()
	timer := time.NewTimer(o.firstDiscoveryTimeout)
	defer timer.Stop()
	for o.anyUnsettled() {
		select {
		case <-o.flightEnded:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

func (o *oidcProviderConfigDiscoverer) anyUnsettled() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, e := range o.entries {
		if !e.settled() {
			return true
		}
	}
	return false
}

// onTargets moves each changed extension to its new entry, creating and queueing an entry
// nobody read before and dropping one nobody reads any more, then starts what it can and
// publishes the extensions' states.
func (o *oidcProviderConfigDiscoverer) onTargets(ctx context.Context, events []krt.Event[discoveryTarget]) {
	o.mu.Lock()
	defer o.mu.Unlock()

	var changed []discoveryTarget
	for _, ev := range events {
		prev, next := ev.Old, ev.New
		if prev != nil && (next == nil || prev.key != next.key) {
			o.detachLocked(prev.ext, prev.key)
		}
		if next == nil {
			o.states.DeleteObject(prev.ext)
			continue
		}
		e := o.entries[next.key]
		if e == nil {
			e = &discoveryEntry{discoveryURL: next.discoveryURL, tls: next.tls, exts: map[string]discoveryTarget{}}
			o.entries[next.key] = e
			o.enqueueLocked(next.key, e)
		}
		e.exts[next.ext] = *next
		changed = append(changed, *next)
	}
	o.dispatchLocked(ctx)
	for _, t := range changed {
		if e := o.entries[t.key]; e != nil {
			o.publishLocked(t, e)
		}
	}
}

// detachLocked removes ext from the entry at key, and drops the entry, cancelling any discovery
// of it, if nothing else reads it.
func (o *oidcProviderConfigDiscoverer) detachLocked(ext string, key discoveryKey) {
	e := o.entries[key]
	if e == nil {
		return
	}
	delete(e.exts, ext)
	if len(e.exts) > 0 {
		return
	}
	if e.flight != nil {
		e.flight.cancel()
	}
	delete(o.entries, key)
	// Drop the client no entry uses any more, so that a rotating CA does not leak a connection
	// pool per rotation.
	for other := range o.entries {
		if other.tlsDigest == key.tlsDigest {
			return
		}
	}
	o.clients.drop(key.tlsDigest)
}

// publishLocked publishes the state of the extension whose target is t, which reads e: its
// outcome, or until there is one, the document it builds from now if its target reuses it, or a
// pending error saying what it waits for, which names the issuer actually pending.
func (o *oidcProviderConfigDiscoverer) publishLocked(t discoveryTarget, e *discoveryEntry) {
	if e.settled() {
		o.states.ConditionalUpdateObject(oidcDiscoveryState{
			ext: t.ext, key: t.key, fromKey: t.key, restOfSpec: t.restOfSpec, cfg: e.cfg, err: e.err,
		})
		return
	}
	if cur := o.states.GetKey(t.ext); cur != nil && t.sameButIssuer(cur) {
		if cur.key != t.key {
			logger.Info("keeping the previous issuer's OpenID provider config while the new issuer is discovered",
				"gateway_extension", t.ext, "issuer_uri", redactURL(t.key.issuerURI))
		}
		o.states.ConditionalUpdateObject(oidcDiscoveryState{
			ext: t.ext, key: t.key, fromKey: cur.fromKey, restOfSpec: t.restOfSpec, cfg: cur.cfg,
		})
		return
	}
	o.states.ConditionalUpdateObject(oidcDiscoveryState{ext: t.ext, key: t.key, err: o.pendingErrLocked(e)})
}

func (o *oidcProviderConfigDiscoverer) pendingErrLocked(e *discoveryEntry) error {
	if e.flight != nil {
		return pendingDiscoveryErr(e.discoveryURL, "")
	}
	if o.inFlight >= o.maxInFlight {
		return pendingDiscoveryErr(e.discoveryURL,
			fmt.Sprintf("waiting for a free slot, %d discoveries already in progress", o.inFlight))
	}
	namespace := ""
	for _, t := range e.exts {
		if namespace == "" || t.namespace < namespace {
			namespace = t.namespace
		}
	}
	return pendingDiscoveryErr(e.discoveryURL, fmt.Sprintf(
		"waiting for a free slot, %d discoveries already in progress for namespace %s",
		o.maxInFlightPerNamespace, namespace))
}

func (o *oidcProviderConfigDiscoverer) enqueueLocked(key discoveryKey, e *discoveryEntry) {
	if e.queued || e.flight != nil {
		return
	}
	e.queued = true
	o.waiting = append(o.waiting, key)
}

// dispatchLocked starts every queued entry, oldest first, that can get a slot charged to one of
// its namespaces, the first in order that has one free. ctx is the discoverer's: nothing starts
// once it is done.
func (o *oidcProviderConfigDiscoverer) dispatchLocked(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	remaining := o.waiting[:0]
	for i, key := range o.waiting {
		if o.inFlight >= o.maxInFlight {
			remaining = append(remaining, o.waiting[i:]...)
			break
		}
		e := o.entries[key]
		if e == nil || !e.queued {
			// Dropped, or re-queued later in the list.
			continue
		}
		namespace := ""
		for _, t := range e.exts {
			if ns := t.namespace; o.inFlightByNamespace[ns] < o.maxInFlightPerNamespace && (namespace == "" || ns < namespace) {
				namespace = ns
			}
		}
		if namespace == "" {
			remaining = append(remaining, key)
			continue
		}
		o.startLocked(ctx, key, e, namespace)
	}
	o.waiting = remaining
}

func (o *oidcProviderConfigDiscoverer) startLocked(parent context.Context, key discoveryKey, e *discoveryEntry, namespace string) {
	// Take the client while the entry holds it, so that dropping the entry releases it: a
	// discovery running past the drop must not create it again.
	client, err := o.clients.get(key.tlsDigest, e.tls)
	if err != nil {
		// A CA bundle that does not parse is a user error on the attached policy, so it is
		// cached and reported like an unreachable provider rather than retried in a loop.
		e.queued = false
		o.recordLocked(key, e, nil, err)
		return
	}
	// A refresh can afford a longer budget than a first discovery: the cached outcome keeps
	// being served meanwhile.
	timeout := o.firstDiscoveryTimeout
	if e.settled() {
		timeout = backgroundDiscoveryTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	flight := &discoveryFlight{namespace: namespace, cancel: cancel}
	e.queued = false
	e.flight = flight
	o.inFlight++
	o.inFlightByNamespace[namespace]++
	go o.runFlight(parent, ctx, key, client, e.discoveryURL, flight)

	if !e.settled() {
		// Its waiting extensions now wait for the discovery rather than for a slot.
		for _, t := range e.exts {
			o.publishLocked(t, e)
		}
	}
}

// runFlight runs one discovery of key under ctx, which is cancelled when the entry is dropped,
// and records its outcome, then releases its slot and starts what it can under parent, the
// discoverer's context.
func (o *oidcProviderConfigDiscoverer) runFlight(
	parent, ctx context.Context,
	key discoveryKey,
	client *http.Client,
	discoveryURL string,
	flight *discoveryFlight,
) {
	defer flight.cancel()
	cfg, err := o.discover(ctx, client, discoveryURL)

	o.mu.Lock()
	defer o.mu.Unlock()
	o.inFlight--
	if o.inFlightByNamespace[flight.namespace]--; o.inFlightByNamespace[flight.namespace] <= 0 {
		delete(o.inFlightByNamespace, flight.namespace)
	}
	// An entry that no longer names this flight was dropped while we were discovering: don't
	// resurrect it. A done parent means shutting down, which must never look like a provider
	// failure: caching "context canceled" would set Err on every OAuth2 extension on the way out.
	if e := o.entries[key]; e != nil && e.flight == flight {
		e.flight = nil
		if parent.Err() == nil {
			o.recordLocked(key, e, cfg, err)
		}
	}
	o.dispatchLocked(parent)
	select {
	case o.flightEnded <- struct{}{}:
	default:
	}
}

// recordLocked stores a discovery outcome for e and publishes it to every extension reading it.
func (o *oidcProviderConfigDiscoverer) recordLocked(key discoveryKey, e *discoveryEntry, cfg *oidcProviderConfig, err error) {
	next := o.newResult(cfg, err, e.failures)
	// A refresh failure must not withdraw a configuration that was already discovered
	// successfully. The provider document rarely changes, the proxies are running with the one
	// we have, and serving the error instead would set Err on the GatewayExtension, which
	// rejects every TrafficPolicy referencing it: a provider blip alone would take down
	// authentication on routes that were working. Serve the last known good config and let the
	// backed-off retry that newResult stamped on next.expiry pick up any change once the
	// provider is reachable again.
	servingLastKnownGood := err != nil && e.cfg != nil
	if servingLastKnownGood {
		next.cfg, next.err = e.cfg, nil
	}
	if err != nil {
		logger.Warn("error discovering OpenID provider config", "issuer_uri", redactURL(key.issuerURI),
			"serving_last_known_good", servingLastKnownGood, "consecutive_failures", next.failures,
			"error", err)
	}
	e.oidcDiscoveryResult = next
	for _, t := range e.exts {
		o.publishLocked(t, e)
	}
}

// refreshOnce queues every cached entry that has expired. It does not wait for the
// re-discoveries: each publishes its own outcome, so one namespace's slow or silent issuers
// delay neither the next pass nor the other namespaces' refreshes.
func (o *oidcProviderConfigDiscoverer) refreshOnce(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	for key, e := range o.entries {
		if e.settled() && now.After(e.expiry) {
			o.enqueueLocked(key, e)
		}
	}
	o.dispatchLocked(ctx)
}

// onceSyncer is a krt.Syncer that is synced once markSynced is called.
type onceSyncer struct {
	once   sync.Once
	synced chan struct{}
}

var _ krt.Syncer = (*onceSyncer)(nil)

func newOnceSyncer() *onceSyncer {
	return &onceSyncer{synced: make(chan struct{})}
}

func (s *onceSyncer) markSynced() {
	s.once.Do(func() { close(s.synced) })
}

func (s *onceSyncer) HasSynced() bool {
	select {
	case <-s.synced:
		return true
	default:
		return false
	}
}

func (s *onceSyncer) WaitUntilSynced(stop <-chan struct{}) bool {
	select {
	case <-s.synced:
		return true
	case <-stop:
		return false
	}
}

// newResult stamps a discovery outcome with the expiry after which run() may retry it.
// priorFailures is the consecutive-failure count of the entry being replaced (0 for a first
// discovery), so that a provider which stays down is polled with an exponential backoff rather
// than at a fixed interval for the whole outage.
func (o *oidcProviderConfigDiscoverer) newResult(cfg *oidcProviderConfig, err error, priorFailures int) oidcDiscoveryResult {
	if err == nil {
		return oidcDiscoveryResult{cfg: cfg, expiry: time.Now().Add(o.cacheRefreshInterval)}
	}

	failures := priorFailures + 1
	ttl := o.failureRetryInterval
	// Cap the shift before it can overflow, then cap the interval itself.
	if shift := min(failures-1, 16); shift > 0 {
		ttl <<= shift
	}
	if ttl > o.cacheRefreshInterval {
		ttl = o.cacheRefreshInterval
	}
	return oidcDiscoveryResult{err: err, expiry: time.Now().Add(ttl), failures: failures}
}

// oidcDiscoveryURL builds the well-known discovery URL for an issuer.
func oidcDiscoveryURL(issuerURI string) (string, error) {
	u, err := url.Parse(issuerURI + wellKnownOpenIDConfPath)
	if err != nil {
		return "", fmt.Errorf("error parsing discovery URL: %w", err)
	}
	return u.String(), nil
}

// redactURL masks the password in rawURL's userinfo so the URL can be logged and surfaced in
// status. The query string is kept, since parameters such as Azure AD B2C's ?p=<policy> help
// tell which provider configuration failed.
func redactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<invalid URL>"
	}
	return u.Redacted()
}

// discover fetches the provider configuration at discoveryURL with client.
func (o *oidcProviderConfigDiscoverer) discover(
	ctx context.Context,
	client *http.Client,
	discoveryURL string,
) (*oidcProviderConfig, error) {
	// Name the URL in the errors built below: they end up in the status of every TrafficPolicy
	// that references the GatewayExtension. Errors from client.Do already name it, with the
	// password masked.
	redactedURL := redactURL(discoveryURL)
	cfg := &oidcProviderConfig{}
	err := retry.Do(func() error {
		requestCtx := context.WithValue(ctx, discoveryRequestContextKey{}, ctx)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, discoveryURL, nil)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}

		req.Header.Set("Accept", oidcAcceptedContentType)
		req.Header.Set("User-Agent", userAgent)

		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("failed to fetch OIDC configuration: %w", err)
		}
		defer resp.Body.Close()

		switch resp.StatusCode {
		// retry on specific 5xx status codes
		case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return fmt.Errorf("error discovering OpenID provider config at %s; unexpected status code %d", redactedURL, resp.StatusCode)

		case http.StatusOK:
			if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
				return retry.Unrecoverable(fmt.Errorf("error decoding OpenID provider config at %s: %w", redactedURL, err))
			}
			// A JSON null decodes without error, into a nil config.
			if cfg == nil {
				return retry.Unrecoverable(fmt.Errorf("empty OpenID provider config at %s", redactedURL))
			}

		default:
			return retry.Unrecoverable(fmt.Errorf("error discovering OpenID provider config at %s; unexpected status code %d", redactedURL, resp.StatusCode))
		}
		return nil
	}, retry.Attempts(5), retry.Delay(100*time.Millisecond), retry.MaxDelay(5*time.Second), retry.DelayType(retry.BackOffDelay), retry.Context(ctx))
	if err != nil {
		return nil, err
	}

	return cfg, nil
}
