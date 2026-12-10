package listener

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/api/annotations"
	"github.com/kgateway-dev/kgateway/v2/api/conditions"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/extensions2/plugins/listenerpolicy"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/query"
	route "github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/httproute"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/metrics"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/routeutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/translator/sslutils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/krtcollections"
	"github.com/kgateway-dev/kgateway/v2/pkg/logging"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
	reports "github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/reporter"
)

var logger = logging.New("translator/listener")

const (
	TcpTlsListenerNoBackendsMessage = "TCP/TLS listener has no valid backends or routes"
	// TcpTlsListenerSNIDomainsOwnedMessage is reported on a TLS listener of a port without
	// TCP or TLS filter chains, when the listener has valid routes that SNI resolution dropped.
	TcpTlsListenerSNIDomainsOwnedMessage = "TLS listener has no programmed routes: the SNI domains of its routes belong to more specific listeners of the port"
	ResourceNotFoundMessageTemplate      = "%s %s/%s not found."
)

type ListenerTranslatorConfig struct {
	ListenerBindIpv6                     bool
	EnableExperimentalGatewayAPIFeatures bool
}

// TranslateListeners translates the set of ListenerIRs required to produce a full output proxy (either from one Gateway or multiple merged Gateways)
func TranslateListeners(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	gateway *ir.Gateway,
	routesForGw *query.RoutesForGwResult,
	reporter reports.Reporter,
	settings ListenerTranslatorConfig,
) []ir.ListenerIR {
	defer metrics.CollectTranslationMetrics(metrics.TranslatorMetricLabels{
		Name:       gateway.Name,
		Namespace:  gateway.Namespace,
		Translator: "TranslateListeners",
	})(nil)

	validatedListeners := validateGateway(gateway, reporter)
	mergedListeners := mergeGWListeners(queries, validatedListeners, *gateway, routesForGw, reporter, settings)
	translatedListeners := mergedListeners.translateListeners(kctx, ctx, queries, reporter)

	return translatedListeners
}

func mergeGWListeners(
	queries query.GatewayQueries,
	listeners []ir.Listener,
	parentGw ir.Gateway,
	routesForGw *query.RoutesForGwResult,
	reporter reports.Reporter,
	settings ListenerTranslatorConfig,
) *MergedListeners {
	ml := &MergedListeners{
		parentGw: parentGw,
		Queries:  queries,
		settings: settings,
	}
	for _, listener := range listeners {
		result := routesForGw.GetListenerResult(listener.Parent, string(listener.Name))
		parentReporter := listener.GetParentReporter(reporter)
		listenerReporter := parentReporter.ListenerName(string(listener.Name))
		var routes []*query.RouteInfo
		if result != nil {
			routes = result.Routes
		}
		ml.AppendListener(listener, routes, listenerReporter)
	}
	return ml
}

type MergedListeners struct {
	parentGw  ir.Gateway
	Listeners []*MergedListener
	Queries   query.GatewayQueries
	settings  ListenerTranslatorConfig
}

func (ml *MergedListeners) AppendListener(
	listener ir.Listener,
	routes []*query.RouteInfo,
	reporter reports.ListenerReporter,
) error {
	switch listener.Protocol {
	case gwv1.HTTPProtocolType:
		ml.appendHttpListener(listener, routes, reporter)
	case gwv1.HTTPSProtocolType:
		ml.appendHttpsListener(listener, routes, reporter)
	// TODO default handling
	case gwv1.TCPProtocolType:
		ml.AppendTcpListener(listener, routes, reporter)
	case gwv1.TLSProtocolType:
		ml.AppendTlsListener(listener, routes, reporter)
	default:
		return fmt.Errorf("unsupported protocol: %v", listener.Protocol)
	}

	return nil
}

// mergedListenerForPort returns the MergedListener of the listener's port, and creates it, without filter
// chains, if the port has none yet.
func (ml *MergedListeners) mergedListenerForPort(listener ir.Listener) *MergedListener {
	port := getListenerPortNumber(listener)
	for _, lis := range ml.Listeners {
		if lis.port == port {
			return lis
		}
	}
	merged := &MergedListener{
		name:     GenerateListenerName(listener),
		port:     port,
		listener: listener,
		gateway:  ml.parentGw,
		settings: ml.settings,
	}
	ml.Listeners = append(ml.Listeners, merged)
	return merged
}

func getListenerPortNumber(listener ir.Listener) gwv1.PortNumber {
	return gwv1.PortNumber(listener.Port)
}

func (ml *MergedListeners) appendHttpListener(
	listener ir.Listener,
	routesWithHosts []*query.RouteInfo,
	reporter reports.ListenerReporter,
) {
	parent := httpFilterChainParent{
		gatewayListenerName: query.GenerateRouteKey(listener.Parent, string(listener.Name)),
		gatewayListener:     listener,
		routesWithHosts:     routesWithHosts,
		attachedPolicies:    listener.AttachedPolicies,
		listenerReporter:    reporter,
	}
	merged := ml.mergedListenerForPort(listener)
	if merged.httpFilterChain != nil {
		merged.httpFilterChain.parents = append(merged.httpFilterChain.parents, parent)
	} else {
		merged.httpFilterChain = &httpFilterChain{parents: []httpFilterChainParent{parent}}
	}
}

func (ml *MergedListeners) appendHttpsListener(
	listener ir.Listener,
	routesWithHosts []*query.RouteInfo,
	reporter reports.ListenerReporter,
) {
	tls := listener.TLS
	if tls == nil {
		tls = &gwv1.ListenerTLSConfig{}
	}

	mfc := httpsFilterChain{
		gatewayListenerName: query.GenerateRouteKey(listener.Parent, string(listener.Name)),
		listener:            listener,
		listenerReporter:    reporter,
		sniDomain:           listener.Hostname,
		tls:                 tls,
		routesWithHosts:     routesWithHosts,
		attachedPolicies:    listener.AttachedPolicies,
	}

	merged := ml.mergedListenerForPort(listener)
	merged.httpsFilterChains = append(merged.httpsFilterChains, mfc)
	merged.sniListeners = append(merged.sniListeners, sniListener{name: mfc.gatewayListenerName, listener: listener})
}

func (ml *MergedListeners) AppendTcpListener(
	listener ir.Listener,
	routeInfos []*query.RouteInfo,
	reporter reports.ListenerReporter,
) {
	parent := tcpFilterChainParent{
		gatewayListenerName: query.GenerateRouteKey(listener.Parent, string(listener.Name)),
		listener:            listener,
		listenerReporter:    reporter,
		routesWithHosts:     routeInfos,
	}
	fc := tcpFilterChain{
		parents:          parent,
		listenerReporter: reporter,
	}

	merged := ml.mergedListenerForPort(listener)
	merged.TcpFilterChains = append(merged.TcpFilterChains, fc)
}

func (ml *MergedListeners) AppendTlsListener(
	listener ir.Listener,
	routeInfos []*query.RouteInfo,
	reporter reports.ListenerReporter,
) {
	tls := listener.TLS
	if tls == nil {
		tls = &gwv1.ListenerTLSConfig{}
	}

	var filterChains []tcpFilterChain
	appendFilterChain := func(routeSet []*query.RouteInfo, sniDomains []string) {
		filterChains = append(filterChains, tcpFilterChain{
			parents: tcpFilterChainParent{
				gatewayListenerName: query.GenerateRouteKey(listener.Parent, string(listener.Name)),
				listener:            listener,
				listenerReporter:    reporter,
				routesWithHosts:     routeSet,
			},
			tls:              tls,
			sniDomains:       sniDomains,
			listenerReporter: reporter,
		})
	}

	if len(routeInfos) == 0 {
		appendFilterChain(nil, listenerSNIDomains(listener))
	} else {
		// The same route can be attached through more than one parentRef. It
		// gets one filter chain, which holds all its attachments so that each
		// parentRef is reported. The SNI domains of the filter chains of the
		// port are resolved by resolvePortSNIDomains, once they are translated.
		var order []routeKey
		attachments := make(map[routeKey][]*query.RouteInfo, len(routeInfos))
		for _, ri := range routeInfos {
			key := keyOfRoute(ri)
			if _, ok := attachments[key]; !ok {
				order = append(order, key)
			}
			attachments[key] = append(attachments[key], ri)
		}
		for _, key := range order {
			appendFilterChain(attachments[key], tlsRouteSNIDomains(listener, attachments[key][0]))
		}
	}

	merged := ml.mergedListenerForPort(listener)
	merged.TcpFilterChains = append(merged.TcpFilterChains, filterChains...)
	merged.sniListeners = append(merged.sniListeners, sniListener{
		name:     query.GenerateRouteKey(listener.Parent, string(listener.Name)),
		listener: listener,
	})
}

func listenerSNIDomains(listener ir.Listener) []string {
	if listener.Hostname == nil {
		return nil
	}
	return []string{string(*listener.Hostname)}
}

func tlsRouteSNIDomains(listener ir.Listener, routeInfo *query.RouteInfo) []string {
	if routeInfo != nil {
		if _, ok := routeInfo.Object.(*ir.TlsRouteIR); ok {
			if hostnames := routeInfo.Hostnames(); len(hostnames) > 0 {
				// A route can list a hostname twice, and Envoy rejects a listener with a
				// filter chain that matches a server name twice.
				domains := make([]string, 0, len(hostnames))
				for _, hostname := range hostnames {
					if !slices.Contains(domains, hostname) {
						domains = append(domains, hostname)
					}
				}
				return domains
			}
		}
	}

	return listenerSNIDomains(listener)
}

type ownedSNIDomains struct {
	// sniDomains are the SNI domains the filter chain owns; nil matches any SNI.
	sniDomains []string
	// ok is false when the filter chain owns no SNI domain, so it is dropped.
	ok bool
	// lost are the SNI domains of the filter chain that are owned by another
	// listener of the port or by another route of the same listener.
	lost []lostSNIDomain
}

type lostSNIDomain struct {
	// domain is the lost SNI domain; "" matches any SNI.
	domain string
	// listener, when set, is the more specific listener of the port that owns
	// the domain. Otherwise, winner is the index of the filter chain that owns it.
	listener string
	winner   int
}

// sniConflictMessage describes the SNI domains a route lost and who owns them.
func sniConflictMessage(owned ownedSNIDomains, routes []*query.RouteInfo) string {
	lost := make([]string, 0, len(owned.lost))
	for _, l := range owned.lost {
		domain := l.domain
		if domain == "" {
			domain = "any SNI"
		}
		if l.listener != "" {
			lost = append(lost, fmt.Sprintf("%s (owned by listener %s)", domain, l.listener))
			continue
		}
		w := routes[l.winner].Object
		lost = append(lost, fmt.Sprintf("%s (owned by %s %s/%s)", domain, w.GetGroupKind().Kind, w.GetNamespace(), w.GetName()))
	}
	if owned.ok {
		return fmt.Sprintf("Programmed for SNI domains [%s]; not programmed for SNI domains owned by other routes: %s",
			strings.Join(owned.sniDomains, ", "), strings.Join(lost, ", "))
	}
	return "Not programmed, all SNI domains are owned by other routes: " + strings.Join(lost, ", ")
}

// translatedTcpChain is a TCP filter chain of the port that translated, with the
// SNI domains it owns once resolvePortSNIDomains has resolved them.
type translatedTcpChain struct {
	source      tcpFilterChain
	filterChain ir.TcpIR
	owned       ownedSNIDomains
}

// programmed returns the filter chain with the SNI domains it owns, and false
// when it owns none, so it is not programmed.
func (c translatedTcpChain) programmed() (ir.TcpIR, bool) {
	fc := c.filterChain
	fc.Matcher.SniDomains = c.owned.sniDomains
	return fc, c.owned.ok
}

// resolvePortSNIDomains assigns each SNI domain of the translated TCP filter
// chains of a port to a single filter chain, and sets the domains each one owns.
// The HTTPS and TLS listeners of a port share one Envoy listener, which Envoy
// rejects when two of its filter chains share an SNI domain.
//
// An SNI domain belongs to the listener of the port with the most specific
// hostname that covers it (portHostnames.owner), as under listener isolation. A filter
// chain of a less specific listener loses it, whether or not that listener
// can serve it; rejectFilterChains then makes sure it is not served by
// a less specific filter chain. Since the hostnames of the listeners of a
// port are unique, and nest whenever they overlap, the filter chains left
// competing for a domain are all on the listener that owns it. Among them,
// the domain goes to the route with the most specific own hostname, then the
// oldest route, then by namespace/name.
//
// A domain that the same route wins on the listener that owns it is not a
// conflict, as the route serves it there. The routes that lost other domains
// are returned as conflicts, one per parentRef.
func resolvePortSNIDomains(translated []translatedTcpChain, hostnames *portHostnames) []conflictedRoute {
	type candidate struct {
		idx           int
		routeHostname string
	}
	routes := make([]*query.RouteInfo, len(translated))
	for i, c := range translated {
		routes[i] = c.source.parents.programmedRoute()
	}
	precedes := func(a, b candidate) bool {
		if c := routeutils.CompareHostnameSpecificity(a.routeHostname, b.routeHostname); c != 0 {
			return c < 0
		}
		aObj, bObj := routes[a.idx].Object.GetSourceObject(), routes[b.idx].Object.GetSourceObject()
		if c := aObj.GetCreationTimestamp().Compare(bObj.GetCreationTimestamp().Time); c != 0 {
			return c < 0
		}
		return types.NamespacedName{Namespace: aObj.GetNamespace(), Name: aObj.GetName()}.String() <
			types.NamespacedName{Namespace: bObj.GetNamespace(), Name: bObj.GetName()}.String()
	}

	// sniDomain is a domain of a filter chain, with the listener that owns it
	// when that is not the filter chain's own listener.
	type sniDomain struct {
		domain string
		owner  string
	}
	domainsOf := make([][]sniDomain, len(translated))
	winners := map[string]candidate{}
	for i, t := range translated {
		c := t.source
		domains := c.sniDomains
		if len(domains) == 0 {
			// A filter chain without SNI domains matches any SNI; track it
			// under "". Only a listener without a hostname has one, and no
			// other listener covers it.
			domains = []string{""}
		}
		routeHostnames := specHostnames(routes[i])
		for _, domain := range domains {
			if owner := hostnames.owner(domain); domain != "" && owner != nil && owner.name != c.parents.gatewayListenerName {
				domainsOf[i] = append(domainsOf[i], sniDomain{domain: domain, owner: owner.name})
				continue
			}
			domainsOf[i] = append(domainsOf[i], sniDomain{domain: domain})
			cand := candidate{idx: i, routeHostname: routeutils.MostSpecificRouteHostname(routeHostnames, domain)}
			if w, ok := winners[domain]; !ok || precedes(cand, w) {
				winners[domain] = cand
			}
		}
	}

	var conflicts []conflictedRoute
	for i := range translated {
		out := &translated[i].owned
		for _, d := range domainsOf[i] {
			w, won := winners[d.domain]
			switch {
			case d.owner != "":
				// Only chains of the owning listener compete for the domain,
				// so its winner, if any, is there.
				if !won || keyOfRoute(routes[w.idx]) != keyOfRoute(routes[i]) {
					out.lost = append(out.lost, lostSNIDomain{domain: d.domain, listener: d.owner})
				}
			case w.idx != i:
				out.lost = append(out.lost, lostSNIDomain{domain: d.domain, winner: w.idx})
			default:
				out.ok = true
				if d.domain != "" {
					out.sniDomains = append(out.sniDomains, d.domain)
				}
			}
		}
		if len(out.lost) == 0 {
			continue
		}
		message := sniConflictMessage(*out, routes)
		programmed := keyOfRoute(routes[i])
		for _, ri := range translated[i].source.parents.routesWithHosts {
			// The other routes of the filter chain were rejected during
			// translation in favor of its programmed route.
			if keyOfRoute(ri) == programmed {
				conflicts = append(conflicts, conflictedRoute{routeInfo: ri, message: message})
			}
		}
	}
	return conflicts
}

// sniListener is an HTTPS or TLS Gateway listener of a port. Its hostname selects
// its filter chains by SNI.
type sniListener struct {
	// name is the listener's key, as in query.GenerateRouteKey.
	name     string
	listener ir.Listener
}

func (l sniListener) hostname() string {
	return string(ptr.Deref(l.listener.Hostname, ""))
}

// portHostnames indexes the HTTPS and TLS Gateway listeners of a port by
// hostname, to answer which listener a hostname belongs to under listener
// isolation: the one with the most specific hostname that covers it. Lookups
// walk the hostname's less specific forms (lessSpecificHostname), so they cost
// its number of labels, not the number of listeners of the port.
type portHostnames struct {
	// byHostname has the listener of each listener hostname; "" for the
	// listener without one. The hostnames of the listeners of a port are unique.
	byHostname map[string]*sniListener
	// moreSpecific has, by listener name, the hostnames of the more specific
	// listeners of the port within the listener's own hostname.
	moreSpecific map[string][]string
}

func newPortHostnames(listeners []sniListener) *portHostnames {
	p := &portHostnames{
		byHostname:   make(map[string]*sniListener, len(listeners)),
		moreSpecific: map[string][]string{},
	}
	for i := range listeners {
		l := &listeners[i]
		if _, ok := p.byHostname[l.hostname()]; !ok {
			p.byHostname[l.hostname()] = l
		}
	}
	for _, l := range listeners {
		hostname := l.hostname()
		for h, ok := lessSpecificHostname(hostname); ok; h, ok = lessSpecificHostname(h) {
			if wider := p.byHostname[h]; wider != nil {
				p.moreSpecific[wider.name] = append(p.moreSpecific[wider.name], hostname)
			}
		}
	}
	return p
}

// owner returns the listener the hostname belongs to: the one with the most
// specific hostname that covers it, or nil if none does.
func (p *portHostnames) owner(hostname string) *sniListener {
	for h, ok := hostname, true; ok; h, ok = lessSpecificHostname(h) {
		if l := p.byHostname[h]; l != nil {
			return l
		}
	}
	return nil
}

// ownedByMoreSpecificListener reports whether the hostname belongs to a
// listener of the port that is more specific than the given one.
func (p *portHostnames) ownedByMoreSpecificListener(listener ir.Listener, hostname string) bool {
	owner := p.owner(hostname)
	return owner != nil && listenerHostnamePrecedes(listener.Hostname, owner.listener.Hostname)
}

// lessSpecificHostname returns the next less specific hostname that covers the
// given one: a.example.com, *.example.com, *.com, then "" for any hostname. It
// returns false for "", which nothing covers.
func lessSpecificHostname(hostname string) (string, bool) {
	if hostname == "" {
		return "", false
	}
	_, parent, ok := strings.Cut(strings.TrimPrefix(hostname, "*."), ".")
	if !ok {
		return "", true
	}
	return "*." + parent, true
}

// routeKey identifies a route regardless of the parentRef it is attached through.
type routeKey struct {
	gk        schema.GroupKind
	namespace string
	name      string
}

func keyOfRoute(routeInfo *query.RouteInfo) routeKey {
	return routeKey{gk: routeInfo.Object.GetGroupKind(), namespace: routeInfo.Object.GetNamespace(), name: routeInfo.Object.GetName()}
}

// programmedRoute returns the route the filter chain is translated from: the
// oldest of its routes by CreationTimestamp. routesWithHosts must not be empty.
func (p tcpFilterChainParent) programmedRoute() *query.RouteInfo {
	return slices.MinFunc(p.routesWithHosts, func(a, b *query.RouteInfo) int {
		return a.Object.GetSourceObject().GetCreationTimestamp().Compare(b.Object.GetSourceObject().GetCreationTimestamp().Time)
	})
}

// sniServedByLessSpecificFilterChain reports whether Envoy would give the
// connections for the SNI domain to one of the filter chains of the port,
// matching sniDomains ("" for any SNI), because it matches a less specific
// wildcard, or any SNI. It is false when a filter chain matches the very same
// domain.
func sniServedByLessSpecificFilterChain(sniDomain string, sniDomains map[string]struct{}) bool {
	if _, ok := sniDomains[sniDomain]; ok {
		return false
	}
	for h, ok := lessSpecificHostname(sniDomain); ok; h, ok = lessSpecificHostname(h) {
		if _, ok := sniDomains[h]; ok {
			return true
		}
	}
	return false
}

// rejectFilterChains returns a filter chain that closes the connections for the
// hostname of each listener of the port (listeners) that no filter chain
// matches exactly while a less specific one would take them, with its
// certificate, client certificate validation and routes. These are the
// hostnames of
//   - HTTPS listeners whose TLS config cannot be translated, for example
//     because their certificate Secret or required client CA is missing;
//   - TLS listeners without a route that translates;
//   - TLS listeners whose TLSRoutes claim only part of the listener hostname.
//
// The rejecting filter chain's tcp_proxy points at the blackhole cluster, which
// is never materialized. A hostname that no filter chain would serve needs
// nothing: Envoy closes connections that match no filter chain.
func rejectFilterChains(listeners []sniListener, sniDomains map[string]struct{}) []ir.TcpIR {
	var filterChains []ir.TcpIR
	for _, l := range listeners {
		hostname := l.hostname()
		if hostname == "" || !sniServedByLessSpecificFilterChain(hostname, sniDomains) {
			continue
		}
		filterChains = append(filterChains, ir.TcpIR{
			FilterChainCommon: ir.FilterChainCommon{
				FilterChainName: l.name,
				StatPrefix:      buildStatPrefix("rejected", l.listener.Port, listenerStatSegments(l.listener)...),
				Matcher:         ir.FilterChainMatch{SniDomains: []string{hostname}},
			},
			BackendRefs: []ir.BackendRefIR{{ClusterName: wellknown.BlackholeClusterName}},
		})
	}
	return filterChains
}

func (ml *MergedListeners) translateListeners(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	reporter reports.Reporter,
) []ir.ListenerIR {
	listeners := make([]ir.ListenerIR, 0, len(ml.Listeners))
	for _, mergedListener := range ml.Listeners {
		listener := mergedListener.TranslateListener(kctx, ctx, queries, reporter)
		listeners = append(listeners, listener)
	}
	return listeners
}

type MergedListener struct {
	name              string
	port              gwv1.PortNumber
	httpFilterChain   *httpFilterChain
	httpsFilterChains []httpsFilterChain
	TcpFilterChains   []tcpFilterChain
	// sniListeners are the HTTPS and TLS Gateway listeners of the port, whose
	// hostnames select a filter chain by SNI.
	sniListeners []sniListener
	listener     ir.Listener
	gateway      ir.Gateway
	settings     ListenerTranslatorConfig
}

func (ml *MergedListener) TranslateListener(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	reporter reports.Reporter,
) ir.ListenerIR {
	// Translate HTTP filter chains
	var httpFilterChains []ir.HttpFilterChainIR
	if ml.httpFilterChain != nil {
		httpFilterChain := ml.httpFilterChain.translateHttpFilterChain(
			ctx,
			ml.name,
			reporter,
		)
		httpFilterChains = append(httpFilterChains, httpFilterChain)
	}

	// Which listener of the port each hostname belongs to.
	hostnames := newPortHostnames(ml.sniListeners)
	// The SNI domains that select the filter chains of the port; "" matches any SNI.
	sniDomains := map[string]struct{}{}

	// Translate HTTPS filter chains. Index the slice so each chain's Listener points
	// into it rather than at a per-iteration copy.
	for i := range ml.httpsFilterChains {
		httpsFilterChain, err := ml.httpsFilterChains[i].translateHttpsFilterChain(
			kctx,
			ctx,
			queries,
			reporter,
			&ml.gateway,
			hostnames,
		)
		if err != nil {
			// Log and skip invalid HTTPS filter chains
			logger.Error("failed to translate HTTPS filter chain for listener", "listener", ml.name, "error", err)
			continue
		}

		httpFilterChains = append(httpFilterChains, *httpsFilterChain)
		sniDomains[string(ptr.Deref(ml.httpsFilterChains[i].sniDomain, ""))] = struct{}{}
	}

	// Translate TCP listeners (if any exist). Every filter chain is translated, so that its
	// routes and the TLS config of its listener are validated and reported, before the SNI
	// domains of the port are resolved, which can drop it.
	var translated []translatedTcpChain
	for _, tfc := range ml.TcpFilterChains {
		if fc := tfc.translateTcpFilterChain(kctx, ctx, queries, ml.name, reporter, &ml.gateway); fc != nil {
			translated = append(translated, translatedTcpChain{source: tfc, filterChain: *fc})
		}
	}
	for _, c := range resolvePortSNIDomains(translated, hostnames) {
		rejectConflictingRoute(c.routeInfo, c.message, reporter)
	}
	var tcpFilterChains []ir.TcpIR
	for _, c := range translated {
		fc, ok := c.programmed()
		if !ok {
			continue
		}
		tcpFilterChains = append(tcpFilterChains, fc)
		if len(fc.Matcher.SniDomains) == 0 {
			sniDomains[""] = struct{}{}
		}
		for _, domain := range fc.Matcher.SniDomains {
			sniDomains[domain] = struct{}{}
		}
	}

	// The port is not programmed for its TCP and TLS listeners when none of their filter chains
	// is: none translated, or SNI resolution dropped all of them.
	if len(ml.TcpFilterChains) > 0 && len(tcpFilterChains) == 0 {
		listenerCondition := reports.ListenerCondition{
			Type:    gwv1.ListenerConditionProgrammed,
			Status:  metav1.ConditionFalse,
			Reason:  gwv1.ListenerReasonInvalid,
			Message: TcpTlsListenerNoBackendsMessage,
		}
		// Report to all TCP filter chains since the entire port failed
		for _, tfc := range ml.TcpFilterChains {
			tfc.listenerReporter.SetCondition(listenerCondition)
		}
		// A listener with a filter chain that translated has valid routes. With no filter chain
		// left on the port, each of them lost its SNI domains to a more specific listener.
		listenerCondition.Message = TcpTlsListenerSNIDomainsOwnedMessage
		for _, c := range translated {
			c.source.listenerReporter.SetCondition(listenerCondition)
		}
	}

	tcpFilterChains = append(tcpFilterChains, rejectFilterChains(ml.sniListeners, sniDomains)...)

	// Get bind address based on ListenerBindIpv6 setting
	bindAddress := "0.0.0.0"
	if ml.settings.ListenerBindIpv6 {
		bindAddress = "::"
	}

	// Create and return the listener with all filter chains and TCP listeners
	return ir.ListenerIR{
		Name:              ml.name,
		BindAddress:       bindAddress,
		BindPort:          uint32(ml.port),       //nolint:gosec // G115: Gateway listener port is int32, always positive, safe to convert to uint32
		AttachedPolicies:  ir.AttachedPolicies{}, // TODO: find policies attached to listener and attach them <- this might not be possible due to listener merging. also a gw listener ~= envoy filter chain; and i don't believe we need policies there
		HttpFilterChain:   httpFilterChains,
		TcpFilterChain:    tcpFilterChains,
		PolicyAncestorRef: ml.listener.PolicyAncestorRef,
	}
}

// tcpFilterChain each one represents a Gateway listener that has been merged into a single kgateway Listener
// (with distinct filter chains). In the case where no Gateway listener merging takes place, every listener
// will use a kgateway AggregatedListener with one TCP filter chain.
type tcpFilterChain struct {
	parents          tcpFilterChainParent
	tls              *gwv1.ListenerTLSConfig
	sniDomains       []string
	listenerReporter reports.ListenerReporter
}

// conflictedRoute is the attachment of a route that lost SNI domains.
type conflictedRoute struct {
	routeInfo *query.RouteInfo
	message   string
}

type tcpFilterChainParent struct {
	gatewayListenerName string
	listener            ir.Listener
	listenerReporter    reports.ListenerReporter
	routesWithHosts     []*query.RouteInfo
}

func (tc *tcpFilterChain) translateTcpFilterChain(
	kctx krt.HandlerContext, ctx context.Context,
	queries query.GatewayQueries,
	parentName string,
	reporter reports.Reporter,
	gateway *ir.Gateway,
) *ir.TcpIR {
	parent := tc.parents
	if len(parent.routesWithHosts) == 0 {
		return nil
	}

	// A TCP listener cannot distinguish between multiple attached routes (there
	// is no SNI to match on), so only one route can be honored. The oldest route
	// by CreationTimestamp wins; any others are rejected with Accepted=False.
	//
	// Note: after #13694, AppendTlsListener creates one filter chain per
	// TLSRoute, so for TLSRoutes len > 1 only means the same route is attached
	// through more than one parentRef.
	r := parent.programmedRoute()
	if len(parent.routesWithHosts) > 1 {
		winner := keyOfRoute(r)
		for _, other := range parent.routesWithHosts {
			// The winning route can also be attached through another parentRef;
			// it must not conflict with itself.
			if keyOfRoute(other) == winner {
				continue
			}
			rejectConflictingRoute(other, fmt.Sprintf("Not programmed, the listener can only serve one route and the older %s %s/%s is programmed",
				r.Object.GetGroupKind().Kind, r.Object.GetNamespace(), r.Object.GetName()), reporter)
			reportBackendErrors(other, reporter)
		}
	}

	switch r.Object.(type) {
	case *ir.TcpRouteIR:
		tRoute := r.Object.(*ir.TcpRouteIR)

		var condition reports.RouteCondition
		if len(tRoute.SourceObject.Spec.Rules) == 1 {
			condition = reports.RouteCondition{
				Type:   gwv1.RouteConditionAccepted,
				Status: metav1.ConditionTrue,
				Reason: gwv1.RouteReasonAccepted,
			}
		} else {
			condition = reports.RouteCondition{
				Type:   gwv1.RouteConditionAccepted,
				Status: metav1.ConditionFalse,
				Reason: gwv1.RouteReasonUnsupportedValue,
			}
		}
		if condition.Status != metav1.ConditionTrue {
			return nil
		}

		parentRefReporters := acceptAttachedParentRefs(r, parent.routesWithHosts, condition, reporter)

		// Ensure unique names by appending the rule index to the TCPRoute name
		tcpHostName := fmt.Sprintf("%s-%s.%s-rule-%d", parentName, tRoute.Namespace, tRoute.Name, 0)
		var backends []ir.BackendRefIR
		for _, backend := range tRoute.Backends {
			// validate that we don't have an error:
			if backend.Err != nil || backend.BackendObject == nil {
				err := backend.Err
				if err == nil {
					err = errors.New("not found")
				}
				for _, parentRefReporter := range parentRefReporters {
					query.ProcessBackendError(err, parentRefReporter)
				}
			}
			// add backend even if we have errors, as according to spec, with multiple destinations,
			// they should fail based of the weights.
			backends = append(backends, backend)
		}
		// Avoid creating a TcpListener if there are no TcpHosts
		if len(backends) == 0 {
			return nil
		}

		tlsConfig, err := translateTLSConfig(kctx, ctx, tc.parents.listener, tc.tls, queries, gateway)
		if err != nil {
			// An error and a non-nil tlsConfig means that the listener is partially valid,
			// and we should continue to translate the listener after writing the error to status
			reportTLSConfigError(err, tc.listenerReporter, tlsConfig != nil)
			if tlsConfig == nil {
				return nil
			}
		}

		if tlsConfig != nil && len(tlsConfig.AlpnProtocols) == 0 {
			tlsConfig.AlpnProtocols = []string{string(annotations.AllowEmptyAlpnProtocols)}
		}

		// On a TLS listener the filter chain must only serve the listener's hostname, as the
		// Envoy listener is shared with the other listeners of the port. Empty for TCP listeners.
		var matcher ir.FilterChainMatch
		matcher.SniDomains = slices.Clone(tc.sniDomains)

		return &ir.TcpIR{
			FilterChainCommon: ir.FilterChainCommon{
				FilterChainName: tcpHostName,
				StatPrefix:      buildStatPrefix("tcp", tc.parents.listener.Port, tRoute.Namespace, tRoute.Name),
				Matcher:         matcher,
				TLS:             tlsConfig,
			},
			BackendRefs:      backends,
			AttachedPolicies: tc.parents.listener.AttachedPolicies,
		}
	case *ir.TlsRouteIR:
		tRoute := r.Object.(*ir.TlsRouteIR)

		var condition reports.RouteCondition
		if len(tRoute.SourceObject.Spec.Rules) == 1 {
			condition = reports.RouteCondition{
				Type:   gwv1.RouteConditionAccepted,
				Status: metav1.ConditionTrue,
				Reason: gwv1.RouteReasonAccepted,
			}
		} else {
			condition = reports.RouteCondition{
				Type:   gwv1.RouteConditionAccepted,
				Status: metav1.ConditionFalse,
				Reason: gwv1.RouteReasonUnsupportedValue,
			}
		}
		if condition.Status != metav1.ConditionTrue {
			return nil
		}

		parentRefReporters := acceptAttachedParentRefs(r, parent.routesWithHosts, condition, reporter)

		// Ensure unique names by appending the rule index to the TLSRoute name
		tcpHostName := fmt.Sprintf("%s-%s.%s-rule-%d", parentName, tRoute.Namespace, tRoute.Name, 0)
		var backends []ir.BackendRefIR
		for _, backend := range tRoute.Backends {
			// validate that we don't have an error:
			if backend.Err != nil || backend.BackendObject == nil {
				err := backend.Err
				if err == nil {
					err = errors.New("not found")
				}
				for _, parentRefReporter := range parentRefReporters {
					query.ProcessBackendError(err, parentRefReporter)
				}
			}
			// add backend even if we have errors, as according to spec, with multiple destinations,
			// they should fail based of the weights.
			backends = append(backends, backend)
		}
		// Avoid creating a TcpListener if there are no TcpHosts
		if len(backends) == 0 {
			return nil
		}

		// Translate TLS config for TLS termination (same as TCPRoute)
		tlsConfig, err := translateTLSConfig(kctx, ctx, tc.parents.listener, tc.tls, queries, gateway)
		if err != nil {
			// An error and a non-nil tlsConfig means that the listener is partially valid,
			// and we should continue to translate the listener after writing the error to status
			reportTLSConfigError(err, tc.listenerReporter, tlsConfig != nil)
			if tlsConfig == nil {
				return nil
			}
		}

		if tlsConfig != nil && len(tlsConfig.AlpnProtocols) == 0 {
			tlsConfig.AlpnProtocols = []string{string(annotations.AllowEmptyAlpnProtocols)}
		}

		var matcher ir.FilterChainMatch
		matcher.SniDomains = slices.Clone(tc.sniDomains)

		return &ir.TcpIR{
			FilterChainCommon: ir.FilterChainCommon{
				FilterChainName: tcpHostName,
				StatPrefix:      buildStatPrefix("tls", tc.parents.listener.Port, tRoute.Namespace, tRoute.Name),
				Matcher:         matcher,
				TLS:             tlsConfig,
			},
			BackendRefs:      backends,
			AttachedPolicies: tc.parents.listener.AttachedPolicies,
		}
	default:
		return nil
	}
}

// acceptAttachedParentRefs sets the condition on each parentRef through which
// the winning route is attached to this listener, and returns their reporters.
// The route can reach the listener through more than one parentRef. Its other
// parentRefs (another listener, another Gateway, or no matching parent) carry
// the status of their own attachment and must not be touched here.
func acceptAttachedParentRefs(
	winner *query.RouteInfo,
	routesWithHosts []*query.RouteInfo,
	condition reports.RouteCondition,
	reporter reports.Reporter,
) []reports.ParentRefReporter {
	winnerKey := keyOfRoute(winner)
	routeReporter := reporter.Route(winner.Object.GetSourceObject())
	var parentRefReporters []reports.ParentRefReporter
	for _, ri := range routesWithHosts {
		if keyOfRoute(ri) != winnerKey {
			continue
		}
		parentRefReporter := routeReporter.ParentRef(&ri.ParentRef)
		parentRefReporter.SetCondition(condition)
		parentRefReporters = append(parentRefReporters, parentRefReporter)
	}
	return parentRefReporters
}

// rejectConflictingRoute sets Programmed=False on the specific listener
// attachment of a route that lost to another route, or SNI domains to another
// listener of the port.
func rejectConflictingRoute(ri *query.RouteInfo, message string, reporter reports.Reporter) {
	condition := reports.RouteCondition{
		Type:    conditions.KgatewayConditionProgrammed,
		Status:  metav1.ConditionFalse,
		Reason:  gwv1.RouteConditionReason("Conflicted"),
		Message: message,
	}
	switch o := ri.Object.(type) {
	case *ir.TcpRouteIR:
		reporter.Route(o.SourceObject).ParentRef(&ri.ParentRef).SetCondition(condition)
	case *ir.TlsRouteIR:
		reporter.Route(o.SourceObject).ParentRef(&ri.ParentRef).SetCondition(condition)
	}
}

// reportBackendErrors reports the backend errors of a TCP or TLS route on the
// specific listener attachment, for a route that is not translated.
func reportBackendErrors(ri *query.RouteInfo, reporter reports.Reporter) {
	var parentRefReporter reports.ParentRefReporter
	var backends []ir.BackendRefIR
	switch o := ri.Object.(type) {
	case *ir.TcpRouteIR:
		parentRefReporter = reporter.Route(o.SourceObject).ParentRef(&ri.ParentRef)
		backends = o.Backends
	case *ir.TlsRouteIR:
		parentRefReporter = reporter.Route(o.SourceObject).ParentRef(&ri.ParentRef)
		backends = o.Backends
	default:
		return
	}
	for _, backend := range backends {
		if backend.Err != nil || backend.BackendObject == nil {
			err := backend.Err
			if err == nil {
				err = errors.New("not found")
			}
			query.ProcessBackendError(err, parentRefReporter)
		}
	}
}

// httpFilterChain each one represents a GW Listener that has been merged into a single Listener (with distinct filter chains).
// In the case where no GW Listener merging takes place, every listener will use a MergedListener with 1 HTTP filter chain.
type httpFilterChain struct {
	parents []httpFilterChainParent
}

func isHostContained(host string, maybeLhost *gwv1.Hostname) bool {
	if maybeLhost == nil {
		return true
	}
	listenerHostname := string(*maybeLhost)
	if strings.HasPrefix(listenerHostname, "*.") {
		if strings.HasSuffix(host, listenerHostname[1:]) {
			return true
		}
	}
	return host == listenerHostname
}

type httpFilterChainParent struct {
	gatewayListenerName string
	gatewayListener     ir.Listener
	routesWithHosts     []*query.RouteInfo
	attachedPolicies    ir.AttachedPolicies
	listenerReporter    reports.ListenerReporter
}

func filterHTTPListenerIsolationHostnames(parent httpFilterChainParent, parents []httpFilterChainParent, hostnames []string) []string {
	filteredHostnames := make([]string, 0, len(hostnames))
	for _, hostname := range hostnames {
		if hostnameOwnedByMoreSpecificHTTPListener(parent, parents, hostname) {
			continue
		}
		filteredHostnames = append(filteredHostnames, hostname)
	}
	return filteredHostnames
}

func hostnameOwnedByMoreSpecificHTTPListener(parent httpFilterChainParent, parents []httpFilterChainParent, routeHostname string) bool {
	for _, candidate := range parents {
		if candidate.gatewayListenerName == parent.gatewayListenerName {
			continue
		}
		if !listenerHostnameCoversRouteHostname(candidate.gatewayListener.Hostname, routeHostname) {
			continue
		}
		if listenerHostnamePrecedes(parent.gatewayListener.Hostname, candidate.gatewayListener.Hostname) {
			return true
		}
	}
	return false
}

func listenerHostnameCoversRouteHostname(listenerHostname *gwv1.Hostname, routeHostname string) bool {
	if listenerHostname == nil || *listenerHostname == "" {
		return true
	}
	if routeHostname == "*" {
		return false
	}

	intersection, ok := query.IntersectHostnames(string(*listenerHostname), routeHostname)
	return ok && intersection == routeHostname
}

func listenerHostnamePrecedes(current, candidate *gwv1.Hostname) bool {
	currentRank, currentSpecificity := listenerHostnamePrecedence(current)
	candidateRank, candidateSpecificity := listenerHostnamePrecedence(candidate)
	if currentRank != candidateRank {
		return candidateRank > currentRank
	}
	return candidateSpecificity > currentSpecificity
}

func listenerHostnamePrecedence(hostname *gwv1.Hostname) (int, int) {
	if hostname == nil || *hostname == "" {
		return 0, 0
	}

	hostnameString := string(*hostname)
	if after, ok := strings.CutPrefix(hostnameString, "*."); ok {
		return 1, strings.Count(after, ".")
	}

	return 2, 0
}

func (httpFilterChain *httpFilterChain) translateHttpFilterChain(
	ctx context.Context,
	parentName string,
	reporter reports.Reporter,
) ir.HttpFilterChainIR {
	routesByHost := map[string]routeutils.SortableRoutes{}
	for _, parent := range httpFilterChain.parents {
		buildRoutesPerHostWithHostnamesFilter(
			ctx,
			routesByHost,
			parent.routesWithHosts,
			reporter,
			func(hostnames []string) []string {
				return filterHTTPListenerIsolationHostnames(parent, httpFilterChain.parents, hostnames)
			},
		)
	}

	var (
		virtualHostNames = map[string]bool{}
		virtualHosts     = []*ir.VirtualHost{}
	)
	for host, vhostRoutes := range routesByHost {
		// find the parent this host belongs to, and use its policies
		var (
			attachedPolicies ir.AttachedPolicies
			listenerRef      ir.Listener
		)
		maxHostnameLen := -1
		for _, p := range httpFilterChain.parents {
			// does this listener's hostname match our host?
			if !isHostContained(host, p.gatewayListener.Hostname) {
				continue
			}
			// calculate the length of the hostname; most specific match wins
			var hostnameLen int
			if p.gatewayListener.Hostname != nil {
				hostnameLen = len(string(*p.gatewayListener.Hostname))
			}
			if hostnameLen > maxHostnameLen {
				attachedPolicies = p.attachedPolicies
				listenerRef = p.gatewayListener
				maxHostnameLen = hostnameLen
			}
		}

		// ensure we sort the routes before creating the vhost
		slices.SortStableFunc(vhostRoutes, func(a, b *routeutils.SortableRoute) int {
			return a.CompareTo(b)
		})

		// ensure we don't create duplicate vhosts
		vhostName := makeVhostName(ctx, parentName, host)
		if virtualHostNames[vhostName] {
			continue
		}
		virtualHostNames[vhostName] = true

		virtualHosts = append(virtualHosts, &ir.VirtualHost{
			Name:             vhostName,
			Hostname:         host,
			Rules:            vhostRoutes.ToRoutes(),
			AttachedPolicies: attachedPolicies,
			ParentRef:        listenerRef,
		})
	}
	// sort vhosts, to make sure the resource is stable
	slices.SortFunc(virtualHosts, func(a, b *ir.VirtualHost) int {
		return cmp.Compare(a.Name, b.Name)
	})

	// TODO: Make a similar change for other filter chains ???
	return ir.HttpFilterChainIR{
		FilterChainCommon: ir.FilterChainCommon{
			FilterChainName: parentName,
			StatPrefix:      buildStatPrefix("http", httpFilterChain.parents[0].gatewayListener.Port),
		},
		// Http plain text filter chains do not have attached policies.
		// Because a single chain is shared across multiple gateway-api listeners, we don't have a clean way
		// of applying listener level policies.
		// For route policies this is not an issue, as they will be applied on the vhost.
		// This is a problem for example if section name on HttpListener policy.
		// it won't attach in that case..
		// i'm pretty sure this is what we want, as we can't attach HCM policies to only some of the vhosts.
		Vhosts: virtualHosts,
	}
}

type httpsFilterChain struct {
	gatewayListenerName string
	// Although the parent gateway is the same for all listeners,
	// they can belong to different listenersets in different namespaces
	listener         ir.Listener
	listenerReporter reports.ListenerReporter
	sniDomain        *gwv1.Hostname
	tls              *gwv1.ListenerTLSConfig
	routesWithHosts  []*query.RouteInfo
	attachedPolicies ir.AttachedPolicies
}

func (hfc *httpsFilterChain) translateHttpsFilterChain(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	reporter reports.Reporter,
	gateway *ir.Gateway,
	hostnames *portHostnames,
) (*ir.HttpFilterChainIR, error) {
	// SNI matching only selects the filter chain. The virtual host is selected by the
	// authority of each request, and a client may reuse a connection for any authority
	// that the certificate covers. So the filter chain does not serve the route hostnames
	// that belong to a more specific listener of the port (hostnames), and answers 421
	// Misdirected Request for those listeners' hostnames, which makes the client retry on
	// a new connection.

	// process routes first, so any route related errors are reported on the httproute.
	routesByHost := map[string]routeutils.SortableRoutes{}
	buildRoutesPerHostWithHostnamesFilter(
		ctx,
		routesByHost,
		hfc.routesWithHosts,
		reporter,
		func(routeHostnames []string) []string {
			owned := make([]string, 0, len(routeHostnames))
			for _, hostname := range routeHostnames {
				if !hostnames.ownedByMoreSpecificListener(hfc.listener, hostname) {
					owned = append(owned, hostname)
				}
			}
			return owned
		},
	)

	var (
		virtualHostNames = map[string]bool{}
		virtualHosts     = []*ir.VirtualHost{}
	)
	addVirtualHost := func(host string, vhostRoutes routeutils.SortableRoutes, misdirected bool) {
		slices.SortStableFunc(vhostRoutes, func(a, b *routeutils.SortableRoute) int {
			return a.CompareTo(b)
		})
		vhostName := makeVhostName(ctx, hfc.gatewayListenerName, host)
		if !virtualHostNames[vhostName] {
			virtualHostNames[vhostName] = true
			virtualHost := &ir.VirtualHost{
				Name:               vhostName,
				Hostname:           host,
				Rules:              vhostRoutes.ToRoutes(),
				MisdirectedRequest: misdirected,
			}
			virtualHosts = append(virtualHosts, virtualHost)
		}
	}
	for host, vhostRoutes := range routesByHost {
		addVirtualHost(host, vhostRoutes, false)
	}
	// The hostnames of the more specific listeners of the port within the chain's own hostname,
	// whose connections SNI matching gives to another filter chain, or refuses. Without a
	// virtual host of their own, a wildcard virtual host of the chain would match them.
	//
	// The chain does not answer 421 for authorities outside its own hostname that another
	// listener serves, which the Gateway API Listener hostname rules ask for too: requests for
	// them get 404.
	for _, host := range hostnames.moreSpecific[hfc.gatewayListenerName] {
		addVirtualHost(host, nil, true)
	}

	var matcher ir.FilterChainMatch
	if hfc.sniDomain != nil {
		matcher.SniDomains = []string{string(*hfc.sniDomain)}
	}

	tlsConfig, err := translateTLSConfig(
		kctx,
		ctx,
		hfc.listener,
		hfc.tls,
		queries,
		gateway,
	)
	if err != nil {
		// An error and a non-nil tlsConfig means that the listener is partially valid,
		// and we should continue to translate the listener after writing the error to status
		reportTLSConfigError(err, hfc.listenerReporter, tlsConfig != nil)
		if tlsConfig == nil {
			return nil, err
		}
	}
	slices.SortFunc(virtualHosts, func(a, b *ir.VirtualHost) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return &ir.HttpFilterChainIR{
		FilterChainCommon: ir.FilterChainCommon{
			FilterChainName: hfc.gatewayListenerName,
			Listener:        &hfc.listener,
			StatPrefix:      buildStatPrefix("https", hfc.listener.Port, listenerStatSegments(hfc.listener)...),
			Matcher:         matcher,
			TLS:             tlsConfig,
		},
		AttachedPolicies: hfc.attachedPolicies,
		Vhosts:           virtualHosts,
	}, nil
}

type routeHostnamesFilter func([]string) []string

func buildRoutesPerHostWithHostnamesFilter(
	ctx context.Context,
	routesByHost map[string]routeutils.SortableRoutes,
	routes []*query.RouteInfo,
	reporter reports.Reporter,
	filter routeHostnamesFilter,
) {
	for _, routeWithHosts := range routes {
		parentRefReporter := reporter.Route(routeWithHosts.Object.GetSourceObject()).ParentRef(&routeWithHosts.ParentRef)
		routes := route.TranslateGatewayHTTPRouteRules(
			ctx,
			routeWithHosts,
			parentRefReporter,
			reporter,
		)
		if len(routes) == 0 {
			// TODO report
			continue
		}

		hostnames := routeHostnamesOrCatchAll(routeWithHosts)
		if filter != nil {
			hostnames = filter(hostnames)
		}
		if len(hostnames) == 0 {
			continue
		}
		routeHostnames := specHostnames(routeWithHosts)
		for _, host := range hostnames {
			routeHostname := routeutils.MostSpecificRouteHostname(routeHostnames, host)
			routesByHost[host] = append(routesByHost[host], routeutils.ToSortable(routeWithHosts.Object.GetSourceObject(), routeHostname, routes)...)
		}
	}
}

// specHostnames returns the hostnames set on the route itself, before they are
// intersected with the listener hostname.
func specHostnames(routeInfo *query.RouteInfo) []string {
	switch r := routeInfo.Object.(type) {
	case *ir.HttpRouteIR:
		return r.GetHostnames()
	case *ir.TlsRouteIR:
		return r.GetHostnames()
	default:
		return nil
	}
}

func routeHostnamesOrCatchAll(routeWithHosts *query.RouteInfo) []string {
	hostnames := routeWithHosts.Hostnames()
	if len(hostnames) == 0 {
		return []string{"*"}
	}
	return hostnames
}

// resolveFrontendTLSConfig resolves the FrontendTLSConfig for a specific port.
// Per-port configuration takes precedence over default configuration.
// Returns nil if no FrontendTLSConfig is present or no validation is configured.
// Returns an error if the FrontendTLSConfig contains an error from processing.
// NOTE: Because a listener can be partially valid when there are multiple certificate references, this function can return both a
// ClientCertificateValidationIR and an error.
// The validationIR represents the validation configuration that could be successfully translated, and the error can be used to write status about the config that couldn't.
func resolveFrontendTLSConfig(port gwv1.PortNumber, frontendTLSConfig *ir.FrontendTLSConfigIR) (*ir.ClientCertificateValidationIR, error) {
	if frontendTLSConfig == nil {
		return nil, nil
	}

	// Check and return in order:
	// 1. Per-port errors
	// 2. Per-port validation
	// 3. Default errors/validation
	if frontendTLSConfig.PortErrors[port] != nil {
		return frontendTLSConfig.PerPortValidation[port], frontendTLSConfig.PortErrors[port]
	}

	if perPortConfig, ok := frontendTLSConfig.PerPortValidation[port]; ok {
		return perPortConfig, nil
	}

	return frontendTLSConfig.DefaultValidation, frontendTLSConfig.DefaultError
}

// translateTLSConfig translates a terminating listener's TLS config, including its client certificate validation.
// NOTE: Because a listener can be partially valid when there are multiple certificate references, this function can return both a TLSConfig
// and an error. The TLSConfig represents the config that could be successfully translated, and the error can be used to write status about the config that couldn't.
func translateTLSConfig(
	kctx krt.HandlerContext,
	ctx context.Context,
	listener ir.Listener,
	tls *gwv1.ListenerTLSConfig,
	queries query.GatewayQueries,
	gateway *ir.Gateway,
) (*ir.TLSConfig, error) {
	// Client certificate validation sources, in precedence order. ListenerPolicy clientCertificateValidation
	// replaces the Gateway's spec.tls.frontend validation. Like the other ListenerPolicy fields, the most
	// specific value wins: a policy targeting the listener (via sectionName) replaces a policy targeting the
	// whole Gateway. ListenerPolicies can only target Gateways, so a ListenerSet listener only has the
	// Gateway-wide policy.
	policySource := listenerPolicyCertSource(listener.AttachedPolicies)
	if policySource == nil {
		policySource = listenerPolicyCertSource(gateway.AttachedListenerPolicies)
	}
	frontendSource := frontendCertSource(listener.Port, gateway.FrontendTLSConfig, gateway.Namespace)
	// A frontend without a valid CA ref fails the listener even when the listener does not terminate TLS,
	// unless a ListenerPolicy replaces it.
	if policySource == nil && frontendSource != nil && len(frontendSource.refs) == 0 {
		return nil, frontendSource.refErr
	}

	if tls == nil {
		return nil, nil
	}
	if tls.Mode == nil ||
		*tls.Mode != gwv1.TLSModeTerminate {
		return nil, nil
	}

	var alpnProtocols []string
	if tls.Options[annotations.AlpnProtocols] != "" {
		alpnProtocols = strings.Split(string(tls.Options[annotations.AlpnProtocols]), ",")
	}

	var certificates []ir.TLSCertificate
	var certErr error
	for _, certRef := range tls.CertificateRefs {
		parentGVK := listener.Parent.GetObjectKind().GroupVersionKind()
		if parentGVK.Empty() {
			switch listener.Parent.(type) {
			case *gwv1.Gateway:
				parentGVK = wellknown.GatewayGVK
			case *gwv1.ListenerSet:
				parentGVK = wellknown.XListenerSetGVK
			}
		}

		// validate secret reference exists
		secret, err := queries.GetSecretForRef(
			kctx,
			ctx,
			parentGVK.GroupKind(),
			listener.Parent.GetNamespace(),
			certRef,
		)
		if err != nil {
			certErr = errors.Join(certErr, err)
			continue
		}

		// Only the validation result is used here; the IR carries the Secret's data as is.
		if err := secret.ValidateTLS(); err != nil {
			certErr = errors.Join(certErr, err)
			continue
		}

		certChain := secret.Data[corev1.TLSCertKey]
		privateKey := secret.Data[corev1.TLSPrivateKeyKey]
		rootCa := secret.Data[corev1.ServiceAccountRootCAKey]

		certificates = append(certificates, ir.TLSCertificate{
			PrivateKey: privateKey,
			CertChain:  certChain,
			CA:         rootCa,
		})
	}
	if len(certificates) == 0 && certErr != nil {
		return nil, certErr
	}

	tlsConfig := &ir.TLSConfig{
		AlpnProtocols: alpnProtocols,
		Certificates:  certificates,
	}
	if err := sslutils.ApplyTLSExtensionOptions(tls.Options, tlsConfig); err != nil {
		return nil, err
	}

	fetchCA := func(r caCertRef) ([]byte, error) {
		data, err := buildCaCertificateReference(kctx, ctx, queries, r.ref, r.fromGVK, r.fromNamespace)
		return []byte(data), err
	}
	validation, ok, validationErr := selectClientCertValidation(listener, fetchCA, policySource, frontendSource)
	if !ok {
		return nil, errors.Join(certErr, validationErr)
	}
	tlsConfig.ClientCertificateValidation = validation

	if !subjectAltNamesHaveCA(tlsConfig) {
		// A failed CA lookup is the cause, so report it as the unresolved ref it is.
		if validationErr != nil {
			return nil, errors.Join(certErr, validationErr)
		}
		return nil, sslutils.ErrVerifySubjectAltNamesRequiresCA
	}

	return tlsConfig, errors.Join(certErr, validationErr)
}

// subjectAltNamesHaveCA reports whether tlsConfig either does not verify subject alt names or has a
// client CA configured from the Gateway-level or ListenerPolicy validation. SAN verification
// without a trusted CA is rejected by Envoy, so a CA ref that failed to resolve does not count.
func subjectAltNamesHaveCA(tlsConfig *ir.TLSConfig) bool {
	if len(tlsConfig.VerifySubjectAltNames) == 0 {
		return true
	}
	return tlsConfig.ClientCertificateValidation != nil && len(tlsConfig.ClientCertificateValidation.CACertificates) > 0
}

// clientCertSource is one source of a listener's client certificate validation: the ListenerPolicies
// attached at one level, or the Gateway's spec.tls.frontend validation for the listener's port.
type clientCertSource struct {
	// name identifies the source in logs.
	name                  string
	refs                  []caCertRef
	require               bool
	allowInsecureFallback bool
	// refErr reports CA refs that were rejected before any fetch, such as refs of an unsupported kind.
	refErr error
}

// caCertRef is a CA certificate ref and the object that holds it. A ref without a namespace resolves in the
// holder's namespace, and a ref to another namespace needs a ReferenceGrant from the holder's kind in that
// namespace.
type caCertRef struct {
	ref           gwv1.ObjectReference
	fromGVK       schema.GroupVersionKind
	fromNamespace string
	// holderName names the object holding ref (of kind fromGVK, in fromNamespace) in errors, which are
	// reported on a listener whose owner may not own that object. Empty for the Gateway's own refs.
	holderName string
}

// selectClientCertValidation returns the client certificate validation of the first source, in order, that
// yields one; nil sources are skipped. A source yields a validation when at least one of its CA certificates
// can be fetched. When none can:
//   - a required source fails the listener: the bool is false, and the error holds only that source's errors, since
//     they are what fails the listener;
//   - an optional source is skipped, and its errors are returned with the result so the listener reports
//     them while it keeps serving.
func selectClientCertValidation(
	listener ir.Listener,
	fetchCA func(caCertRef) ([]byte, error),
	sources ...*clientCertSource,
) (*ir.ClientCertificateValidation, bool, error) {
	var skippedErr error
	for _, s := range sources {
		if s == nil {
			continue
		}
		validation, err := s.fetch(fetchCA)
		if validation != nil {
			return validation, true, errors.Join(skippedErr, err)
		}
		if s.require {
			logger.Error("no CA certificate could be fetched for required client certificate validation, failing listener",
				"listener", listener.Name,
				"port", listener.Port,
				"validation_source", s.name,
				"error", err)
			return nil, false, err
		}
		logger.Warn("no CA certificate could be fetched for optional client certificate validation, skipping it",
			"listener", listener.Name,
			"port", listener.Port,
			"validation_source", s.name,
			"error", err)
		skippedErr = errors.Join(skippedErr, err)
	}
	return nil, true, skippedErr
}

// fetch returns the source's validation with the CA certificates that could be fetched, or nil if none could,
// and the errors for the refs that could not.
func (s *clientCertSource) fetch(fetchCA func(caCertRef) ([]byte, error)) (*ir.ClientCertificateValidation, error) {
	errs := s.refErr
	var caCertificates [][]byte
	for _, r := range s.refs {
		data, err := fetchCA(r)
		if err != nil {
			if r.holderName != "" {
				err = fmt.Errorf("%s %s/%s: %w", r.fromGVK.Kind, r.fromNamespace, r.holderName, err)
			}
			errs = errors.Join(errs, err)
			continue
		}
		caCertificates = append(caCertificates, data)
	}
	if len(caCertificates) == 0 {
		return nil, errs
	}
	return &ir.ClientCertificateValidation{
		CACertificates:           caCertificates,
		RequireClientCertificate: s.require,
		AllowInsecureFallback:    s.allowInsecureFallback,
	}, errs
}

// frontendCertSource returns the Gateway's spec.tls.frontend validation for port, or nil if none is configured.
// A frontend whose CA refs are all invalid is a required source without refs: it fails the listener whatever
// its mode.
func frontendCertSource(port gwv1.PortNumber, frontendTLSConfig *ir.FrontendTLSConfigIR, gatewayNamespace string) *clientCertSource {
	validation, err := resolveFrontendTLSConfig(port, frontendTLSConfig)
	if validation == nil || len(validation.CACertificateRefs) == 0 {
		if err == nil {
			return nil
		}
		return &clientCertSource{name: "spec.tls.frontend", require: true, refErr: err}
	}
	source := &clientCertSource{
		name:                  "spec.tls.frontend",
		require:               validation.RequireClientCertificate,
		allowInsecureFallback: validation.AllowInsecureFallback,
		refErr:                err,
	}
	source.refs = make([]caCertRef, 0, len(validation.CACertificateRefs))
	for _, ref := range validation.CACertificateRefs {
		source.refs = append(source.refs, caCertRef{ref: ref, fromGVK: wellknown.GatewayGVK, fromNamespace: gatewayNamespace})
	}
	return source
}

// listenerPolicyCertSource aggregates the clientCertificateValidation of the ListenerPolicies attached at one
// level (a listener, or the whole Gateway): their unique CA refs, required if any policy requires it.
// Each ref is held by its own ListenerPolicy. That is not always in the namespace of the listener's parent: a
// policy in the global policy namespace can select a Gateway by label, and a Gateway-wide policy applies to
// ListenerSet listeners in other namespaces.
// Returns nil if no attached ListenerPolicy configures clientCertificateValidation.
func listenerPolicyCertSource(attachedPolicies ir.AttachedPolicies) *clientCertSource {
	type refKey struct {
		fromNamespace, group, kind, name, namespace string
	}
	seen := make(map[refKey]bool)
	var refs []caCertRef
	var require bool
	// Untrusted certificates are accepted only if every policy that configures validation accepts them.
	allowInsecureFallback := true
	for _, polAtt := range attachedPolicies.Policies[wellknown.ListenerPolicyGVK.GroupKind()] {
		listenerPol, ok := polAtt.PolicyIr.(*listenerpolicy.ListenerPolicyIR)
		if !ok || listenerPol == nil || polAtt.PolicyRef == nil {
			// Every ListenerPolicy attachment records its policy; only global policies, which are never
			// ListenerPolicies, do not.
			continue
		}
		certVal := listenerPol.GetClientCertificateValidation()
		if certVal == nil {
			continue
		}
		policyNamespace := polAtt.PolicyRef.Namespace
		for _, ref := range certVal.CACertificateRefs {
			key := refKey{
				fromNamespace: policyNamespace,
				group:         string(ref.Group),
				kind:          string(ref.Kind),
				name:          string(ref.Name),
				namespace:     string(ptr.Deref(ref.Namespace, "")),
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			refs = append(refs, caCertRef{
				ref:           ref,
				fromGVK:       wellknown.ListenerPolicyGVK,
				fromNamespace: policyNamespace,
				holderName:    polAtt.PolicyRef.Name,
			})
		}
		require = require || certVal.RequireClientCertificate
		allowInsecureFallback = allowInsecureFallback && certVal.AllowInsecureFallback
	}
	if len(refs) == 0 {
		return nil
	}
	return &clientCertSource{name: "ListenerPolicy", refs: refs, require: require, allowInsecureFallback: allowInsecureFallback}
}

// buildCaCertificateReference fetches and extracts a CA certificate from either a ConfigMap or Secret
// referenced by the given ObjectReference. Returns the CA certificate data as a string.
func buildCaCertificateReference(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	caCertRef gwv1.ObjectReference,
	parentGVK schema.GroupVersionKind,
	parentNamespace string,
) (string, error) {
	switch {
	case string(caCertRef.Group) == wellknown.ConfigMapGVK.Group && string(caCertRef.Kind) == wellknown.ConfigMapGVK.Kind:
		// Fetch ConfigMap
		configMap, err := queries.GetConfigMapForRef(
			kctx,
			ctx,
			parentGVK.GroupKind(),
			parentNamespace,
			caCertRef,
		)
		if err != nil {
			// If its a missing reference grant error, return the CA Certificate specific error
			if errors.Is(err, krtcollections.ErrMissingReferenceGrant) {
				return "", fmt.Errorf("failed to fetch CA certificate ConfigMap %s/%s: %w", caCertRef.Name, parentNamespace, sslutils.ErrMissingCaCertificateRefGrant)
			}
			// If its not a missing reference grant error, return the invalid certificate ref error
			return "", fmt.Errorf("failed to fetch CA certificate ConfigMap %s/%s: %w", caCertRef.Name, parentNamespace, sslutils.ErrInvalidCACertificateRef)
		}

		// Extract CA certificate from ConfigMap
		caCertData, err := sslutils.GetCACertFromConfigMap(configMap)
		if err != nil {
			return "", fmt.Errorf("failed to extract CA certificate from ConfigMap %s/%s: %w", configMap.Namespace, configMap.Name, err)
		}
		return caCertData, nil

	case string(caCertRef.Group) == wellknown.SecretGVK.Group && string(caCertRef.Kind) == wellknown.SecretGVK.Kind:
		// Convert ObjectReference to SecretObjectReference
		secretObjRef := gwv1.SecretObjectReference{
			Name:      caCertRef.Name,
			Namespace: caCertRef.Namespace,
		}
		if caCertRef.Group != "" {
			group := gwv1.Group(caCertRef.Group)
			secretObjRef.Group = &group
		}
		if caCertRef.Kind != "" {
			kind := gwv1.Kind(caCertRef.Kind)
			secretObjRef.Kind = &kind
		}

		secret, err := queries.GetSecretForRef(
			kctx,
			ctx,
			parentGVK.GroupKind(),
			parentNamespace,
			secretObjRef,
		)
		if err != nil {
			return "", fmt.Errorf("failed to fetch CA certificate Secret %s/%s: %w", caCertRef.Name, parentNamespace, err)
		}

		// Extract CA certificate from Secret
		caCertData, err := sslutils.GetCACertFromSecret(secret)
		if err != nil {
			return "", fmt.Errorf("failed to extract CA certificate from Secret %s/%s: %w", secret.Namespace, secret.Name, err)
		}
		return caCertData, nil

	// Should never happen as we validate the reference type in validateCAReferenceType
	default:
		return "", fmt.Errorf("unsupported CA certificate reference type: %s/%s", caCertRef.Group, caCertRef.Kind)
	}
}

// reportTLSConfigError reports TLS configuration errors by setting appropriate listener conditions.
func reportTLSConfigError(err error, listenerReporter reports.ListenerReporter, partiallyValid bool) {
	reason := gwv1.ListenerReasonInvalidCertificateRef
	message := "Invalid certificate ref(s)."
	acceptedReason := gwv1.ListenerReasonInvalid
	resolvedRefsOK := false

	switch {
	case errors.Is(err, krtcollections.ErrMissingReferenceGrant):
		reason = gwv1.ListenerReasonRefNotPermitted
		message = "Reference not permitted by ReferenceGrant."
	case errors.Is(err, sslutils.ErrMissingCaCertificateRefGrant):
		reason = gwv1.ListenerReasonRefNotPermitted
		acceptedReason = sslutils.ListenerReasonNoValidCACertificate
		message = err.Error()
	case errors.Is(err, sslutils.ErrInvalidTlsSecret):
		message = err.Error()
	case errors.Is(err, sslutils.ErrVerifySubjectAltNamesRequiresCA):
		// verify-subject-alt-names requires CA is a TLS configuration issue,
		// not a certificate reference problem — the secret refs resolved fine.
		resolvedRefsOK = true
		message = err.Error()
	case errors.Is(err, sslutils.ErrInvalidCACertificateRef):
		reason = sslutils.ListenerReasonInvalidCACertificateRef
		acceptedReason = sslutils.ListenerReasonNoValidCACertificate
		message = err.Error()
	case errors.Is(err, sslutils.ErrInvalidCACertificateKind):
		reason = sslutils.ListenerReasonInvalidCACertificateKind
		acceptedReason = sslutils.ListenerReasonNoValidCACertificate
		message = err.Error()
	case errors.Is(err, sslutils.ErrUnknownTLSExtensionOption):
		// Unknown TLS extension options are not a certificate reference problem;
		// the cert refs resolved fine. Per the Gateway API spec, this is an
		// Invalid condition on Programmed/Accepted, not a ResolvedRefs issue.
		resolvedRefsOK = true
		message = err.Error()
	}

	if notFoundErr, ok := errors.AsType[*krtcollections.NotFoundError](err); ok {
		resourceType := notFoundErr.NotFoundObj.Kind
		if resourceType == "" {
			resourceType = "Resource"
		}
		message = fmt.Sprintf(ResourceNotFoundMessageTemplate, resourceType, notFoundErr.NotFoundObj.Namespace, notFoundErr.NotFoundObj.Name)
	}

	// When resolvedRefsOK is true, do not set a ResolvedRefs condition at all
	// — listenerConditionsWithDefaults sets ResolvedRefs=True as the default
	// for any condition type that was not explicitly set. We only need to
	// override it when references genuinely failed to resolve.
	if !resolvedRefsOK {
		listenerReporter.SetCondition(reports.ListenerCondition{
			Type:    gwv1.ListenerConditionResolvedRefs,
			Status:  metav1.ConditionFalse,
			Reason:  reason,
			Message: message,
		})
	}

	// Accepted and Programmed conditions are set to true if the listener is partially valid
	acceptedProgrammedStatus := metav1.ConditionFalse
	if partiallyValid {
		acceptedProgrammedStatus = metav1.ConditionTrue
	}

	listenerReporter.SetCondition(reports.ListenerCondition{
		Type:    gwv1.ListenerConditionProgrammed,
		Status:  acceptedProgrammedStatus,
		Reason:  gwv1.ListenerReasonInvalid,
		Message: message,
	})

	listenerReporter.SetCondition(reports.ListenerCondition{
		Type:    gwv1.ListenerConditionAccepted,
		Status:  acceptedProgrammedStatus,
		Reason:  acceptedReason,
		Message: message,
	})
}

// makeVhostName computes the name of a virtual host based on the parent name and domain.
func makeVhostName(
	ctx context.Context,
	parentName string,
	domain string,
) string {
	return utils.SanitizeForEnvoy(ctx, parentName+"~"+domain, "vHost")
}

func GenerateListenerName(listener ir.Listener) string {
	return GenerateListenerNameFromPort(listener.Port)
}

func GenerateListenerNameFromPort(port gwv1.PortNumber) string {
	// Add a ~ to make sure the name won't collide with user provided names in other listeners
	return fmt.Sprintf("listener~%d", port)
}

// Stat prefixes surface in user-facing metrics (e.g. the
// envoy_http_conn_manager_prefix and envoy_tcp_prefix tags), so they follow
// their own stable format instead of reusing filter chain names:
//
//	http_<port>                                        plain HTTP (all listeners on the port share one chain)
//	https_<port>_<section>                             HTTPS Gateway listener
//	https_<port>_<lsNamespace>_<lsName>_<section>      HTTPS ListenerSet listener
//	tcp_<port>_<routeNamespace>_<routeName>            TCPRoute
//	tls_<port>_<routeNamespace>_<routeName>            TLSRoute
//	rejected_<port>_<section>                          refused hostname of an HTTPS or TLS Gateway listener
//	rejected_<port>_<lsNamespace>_<lsName>_<section>   refused hostname of an HTTPS or TLS ListenerSet listener
//
// Segments are joined with "_", which Kubernetes names never contain, and the
// IR translator replaces "." with "_" so each prefix is a single stat segment.
func buildStatPrefix(protocol string, port gwv1.PortNumber, segments ...string) string {
	return strings.Join(append([]string{protocol, strconv.Itoa(int(port))}, segments...), "_")
}

// listenerStatSegments identifies a Gateway API listener within its Gateway:
// the section name alone for a Gateway, prefixed by namespace and name for a
// ListenerSet.
func listenerStatSegments(listener ir.Listener) []string {
	if _, ok := listener.Parent.(*gwv1.Gateway); ok || listener.Parent == nil {
		return []string{string(listener.Name)}
	}
	return []string{listener.Parent.GetNamespace(), listener.Parent.GetName(), string(listener.Name)}
}
