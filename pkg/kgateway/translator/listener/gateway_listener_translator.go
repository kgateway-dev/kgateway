package listener

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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
	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/shared"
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
	ResourceNotFoundMessageTemplate = "%s %s/%s not found."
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

// newMergedListener returns a MergedListener for listener on port, without filter chains.
func (ml *MergedListeners) newMergedListener(listener ir.Listener, port gwv1.PortNumber) *MergedListener {
	return &MergedListener{
		name:     GenerateListenerName(listener),
		port:     port,
		listener: listener,
		gateway:  ml.parentGw,
		settings: ml.settings,
	}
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
	fc := &httpFilterChain{
		parents: []httpFilterChainParent{parent},
	}

	finalPort := getListenerPortNumber(listener)
	for _, lis := range ml.Listeners {
		if lis.port != finalPort {
			continue
		}
		if lis.httpFilterChain != nil {
			lis.httpFilterChain.parents = append(lis.httpFilterChain.parents, parent)
		} else {
			lis.httpFilterChain = fc
		}
		return
	}

	// create a new filter chain for the listener
	merged := ml.newMergedListener(listener, finalPort)
	merged.httpFilterChain = fc
	ml.Listeners = append(ml.Listeners, merged)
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

	// Perform the port transformation away from privileged ports only once to use
	// during both lookup and when appending the listener.
	finalPort := getListenerPortNumber(listener)
	for _, lis := range ml.Listeners {
		if lis.port == finalPort {
			lis.httpsFilterChains = append(lis.httpsFilterChains, mfc)
			return
		}
	}

	merged := ml.newMergedListener(listener, finalPort)
	merged.httpsFilterChains = []httpsFilterChain{mfc}
	ml.Listeners = append(ml.Listeners, merged)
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

	finalPort := getListenerPortNumber(listener)
	for _, lis := range ml.Listeners {
		if lis.port == finalPort {
			lis.TcpFilterChains = append(lis.TcpFilterChains, fc)
			return
		}
	}

	// create a new filter chain for the listener
	merged := ml.newMergedListener(listener, finalPort)
	merged.TcpFilterChains = []tcpFilterChain{fc}
	ml.Listeners = append(ml.Listeners, merged)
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
		// The same route can be attached through more than one parentRef; group
		// its entries, first entry first.
		attachments := make(map[routeKey][]*query.RouteInfo, len(routeInfos))
		for _, ri := range routeInfos {
			key := keyOfRoute(ri)
			attachments[key] = append(attachments[key], ri)
		}
		var conflicted []conflictedRoute
		for i, owned := range resolveTLSRouteSNIDomains(listener, routeInfos) {
			if len(owned.lost) > 0 {
				conflicted = append(conflicted, conflictedRoute{
					routeInfo: routeInfos[i],
					message:   sniConflictMessage(owned, routeInfos),
					partial:   owned.ok,
				})
			}
			// A duplicate shares the filter chain of its first entry, so it is
			// added to that chain's routes to have its parentRef reported.
			if owned.ok && !owned.duplicate {
				appendFilterChain(attachments[keyOfRoute(routeInfos[i])], owned.sniDomains)
			}
		}
		// Every lost SNI domain has a winning route, so there is at least one
		// filter chain to report the conflicts from.
		if len(conflicted) > 0 && len(filterChains) > 0 {
			filterChains[0].conflictedRoutes = conflicted
		}
	}

	finalPort := getListenerPortNumber(listener)
	for _, lis := range ml.Listeners {
		if lis.port == finalPort {
			lis.TcpFilterChains = append(lis.TcpFilterChains, filterChains...)
			return
		}
	}

	// create a new filter chain for the listener
	merged := ml.newMergedListener(listener, finalPort)
	merged.TcpFilterChains = filterChains
	ml.Listeners = append(ml.Listeners, merged)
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
				return slices.Clone(hostnames)
			}
		}
	}

	return listenerSNIDomains(listener)
}

type ownedSNIDomains struct {
	// sniDomains are the SNI domains the route owns; nil matches any SNI.
	sniDomains []string
	// ok is false when every SNI domain of the route is owned by another route.
	ok bool
	// lost are the SNI domains of the route that are owned by other routes.
	lost []lostSNIDomain
	// duplicate is true when an earlier entry is the same route attached to the
	// listener through another parentRef. Only the earlier entry is resolved;
	// a duplicate copies its result, so every parentRef reports a conflict.
	duplicate bool
}

type lostSNIDomain struct {
	// domain is the lost SNI domain; "" matches any SNI.
	domain string
	// winner is the index in routeInfos of the route that owns the domain.
	winner int
}

// sniConflictMessage describes the SNI domains a route lost and the routes
// that own them.
func sniConflictMessage(owned ownedSNIDomains, routeInfos []*query.RouteInfo) string {
	lost := make([]string, 0, len(owned.lost))
	for _, l := range owned.lost {
		domain := l.domain
		if domain == "" {
			domain = "any SNI"
		}
		w := routeInfos[l.winner].Object
		lost = append(lost, fmt.Sprintf("%s (owned by %s %s/%s)", domain, w.GetGroupKind().Kind, w.GetNamespace(), w.GetName()))
	}
	if owned.ok {
		return fmt.Sprintf("Programmed for SNI domains [%s]; not programmed for SNI domains owned by other routes: %s",
			strings.Join(owned.sniDomains, ", "), strings.Join(lost, ", "))
	}
	return "Not programmed, all SNI domains are owned by other routes: " + strings.Join(lost, ", ")
}

// resolveTLSRouteSNIDomains assigns each SNI domain of a TLS listener to a
// single route, since Envoy rejects filter chains with identical matches. The
// result is indexed like routeInfos.
//
// Routes whose hostnames intersect with the listener hostname to the same SNI
// domain are ordered by the specificity of their own hostnames, then by
// creation timestamp (oldest first), then by namespace/name.
func resolveTLSRouteSNIDomains(listener ir.Listener, routeInfos []*query.RouteInfo) []ownedSNIDomains {
	type candidate struct {
		idx           int
		routeHostname string
	}
	precedes := func(a, b candidate) bool {
		if c := routeutils.CompareHostnameSpecificity(a.routeHostname, b.routeHostname); c != 0 {
			return c < 0
		}
		aObj, bObj := routeInfos[a.idx].Object.GetSourceObject(), routeInfos[b.idx].Object.GetSourceObject()
		if c := aObj.GetCreationTimestamp().Compare(bObj.GetCreationTimestamp().Time); c != 0 {
			return c < 0
		}
		return types.NamespacedName{Namespace: aObj.GetNamespace(), Name: aObj.GetName()}.String() <
			types.NamespacedName{Namespace: bObj.GetNamespace(), Name: bObj.GetName()}.String()
	}

	// A route without SNI domains matches any SNI; track it under "".
	domainsOrCatchAll := func(domains []string) []string {
		if len(domains) == 0 {
			return []string{""}
		}
		return domains
	}

	// The same route can reach the listener through more than one parentRef
	// (for example one by sectionName and one by port). It must not conflict
	// with itself, so only its first entry is resolved.
	first := map[routeKey]int{}
	duplicateOf := make([]int, len(routeInfos))
	duplicate := make([]bool, len(routeInfos))
	for i, routeInfo := range routeInfos {
		key := keyOfRoute(routeInfo)
		if j, ok := first[key]; ok {
			duplicate[i], duplicateOf[i] = true, j
			continue
		}
		first[key] = i
	}

	domains := make([][]string, len(routeInfos))
	winners := map[string]candidate{}
	for i, routeInfo := range routeInfos {
		if duplicate[i] {
			continue
		}
		domains[i] = tlsRouteSNIDomains(listener, routeInfo)
		if !producesTcpFilterChain(routeInfo) {
			// Rejected later; it must not take SNI domains from valid routes.
			continue
		}
		routeHostnames := specHostnames(routeInfo)
		for _, domain := range domainsOrCatchAll(domains[i]) {
			c := candidate{idx: i, routeHostname: routeutils.MostSpecificRouteHostname(routeHostnames, domain)}
			if w, ok := winners[domain]; !ok || precedes(c, w) {
				winners[domain] = c
			}
		}
	}

	out := make([]ownedSNIDomains, len(routeInfos))
	for i, routeInfo := range routeInfos {
		switch {
		case duplicate[i]:
			continue
		case !producesTcpFilterChain(routeInfo):
			out[i] = ownedSNIDomains{sniDomains: domains[i], ok: true}
			continue
		}
		for _, domain := range domainsOrCatchAll(domains[i]) {
			if w := winners[domain].idx; w != i {
				out[i].lost = append(out[i].lost, lostSNIDomain{domain: domain, winner: w})
			} else if domain != "" {
				out[i].sniDomains = append(out[i].sniDomains, domain)
			}
		}
		out[i].ok = len(out[i].lost) == 0 || len(out[i].sniDomains) > 0
	}
	// Duplicates come after their first entry, which is resolved by now.
	for i := range routeInfos {
		if duplicate[i] {
			out[i] = out[duplicateOf[i]]
			out[i].duplicate = true
		}
	}
	return out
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

// producesTcpFilterChain reports whether translateTcpFilterChain can produce a
// filter chain for the route.
func producesTcpFilterChain(routeInfo *query.RouteInfo) bool {
	switch r := routeInfo.Object.(type) {
	case *ir.TcpRouteIR:
		return len(r.SourceObject.Spec.Rules) == 1 && len(r.Backends) > 0
	case *ir.TlsRouteIR:
		return len(r.SourceObject.Spec.Rules) == 1 && len(r.Backends) > 0
	default:
		return false
	}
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
	listener          ir.Listener
	gateway           ir.Gateway
	settings          ListenerTranslatorConfig
}

func (ml *MergedListener) TranslateListener(
	kctx krt.HandlerContext,
	ctx context.Context,
	queries query.GatewayQueries,
	reporter reports.Reporter,
) ir.ListenerIR {
	bindPort := uint32(ml.port) //nolint:gosec // G115: Gateway listener port is int32, always positive, safe to convert to uint32

	// Translate HTTP filter chains
	var httpFilterChains []ir.HttpFilterChainIR
	var attachedPolicies ir.AttachedPolicies
	if ml.httpFilterChain != nil {
		httpFilterChain := ml.httpFilterChain.translateHttpFilterChain(
			ctx,
			ml.name,
			reporter,
		)
		httpFilterChains = append(httpFilterChains, httpFilterChain)
		// Listeners of other protocols cannot share the port of an HTTP listener, so the
		// ListenerPolicies of the HTTP filter chain configure the whole Envoy listener too.
		attachedPolicies = httpFilterChain.AttachedPolicies
		ml.httpFilterChain.reportSharedPolicies(reporter, ml.listener.PolicyAncestorRef, attachedPolicies.Policies[listenerPolicyGK])
	}

	// Translate HTTPS filter chains. Index the slice so each chain's Listener points
	// into it rather than at a per-iteration copy.
	for i := range ml.httpsFilterChains {
		httpsFilterChain, err := ml.httpsFilterChains[i].translateHttpsFilterChain(
			kctx,
			ctx,
			queries,
			reporter,
			&ml.gateway,
		)
		if err != nil {
			// Log and skip invalid HTTPS filter chains
			logger.Error("failed to translate HTTPS filter chain for listener", "listener", ml.name, "error", err)
			continue
		}

		httpFilterChains = append(httpFilterChains, *httpsFilterChain)
		reportPortScopedSettings(reporter, ml.listener.PolicyAncestorRef, bindPort, ml.httpsFilterChains[i].attachedPolicies)
	}

	// Translate TCP listeners (if any exist)
	var matchedTcpListeners []ir.TcpIR
	for _, tfc := range ml.TcpFilterChains {
		if tcpListener := tfc.translateTcpFilterChain(kctx, ctx, queries, ml.name, reporter, &ml.gateway); tcpListener != nil {
			matchedTcpListeners = append(matchedTcpListeners, *tcpListener)
			reportPortScopedSettings(reporter, ml.listener.PolicyAncestorRef, bindPort, tfc.parents.listener.AttachedPolicies)
		}
	}

	// Only report errors if ALL TCP filter chains failed (port is not programmed)
	if len(ml.TcpFilterChains) > 0 && len(matchedTcpListeners) == 0 {
		// All TCP filter chains failed - the port is not programmed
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
	}

	// Get bind address based on ListenerBindIpv6 setting
	bindAddress := "0.0.0.0"
	if ml.settings.ListenerBindIpv6 {
		bindAddress = "::"
	}

	// Create and return the listener with all filter chains and TCP listeners
	return ir.ListenerIR{
		Name:              ml.name,
		BindAddress:       bindAddress,
		BindPort:          bindPort,
		AttachedPolicies:  attachedPolicies,
		HttpFilterChain:   httpFilterChains,
		TcpFilterChain:    matchedTcpListeners,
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
	// conflictedRoutes are routes on the same Gateway listener that lost some
	// or all of their SNI domains to other routes.
	conflictedRoutes []conflictedRoute
}

type conflictedRoute struct {
	routeInfo *query.RouteInfo
	message   string
	// partial is true when the route still owns some SNI domains, so it is
	// translated, and its backends validated, in its own filter chain.
	partial bool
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
	for _, c := range tc.conflictedRoutes {
		rejectConflictingRoute(c.routeInfo, c.message, reporter)
		if !c.partial {
			// The route is never translated, so validate its backends here to
			// report ResolvedRefs.
			reportBackendErrors(c.routeInfo, reporter)
		}
	}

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
	r := slices.MinFunc(parent.routesWithHosts, func(a, b *query.RouteInfo) int {
		return a.Object.GetSourceObject().GetCreationTimestamp().Compare(b.Object.GetSourceObject().GetCreationTimestamp().Time)
	})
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
			AttachedPolicies: tc.chainPolicies(),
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
			AttachedPolicies: tc.chainPolicies(),
		}
	default:
		return nil
	}
}

// chainPolicies returns the policies of the chain's listener that the filter chain takes.
func (tc *tcpFilterChain) chainPolicies() ir.AttachedPolicies {
	listener := tc.parents.listener
	port := uint32(listener.Port) //nolint:gosec // G115: Gateway listener port is int32, always positive, safe to convert to uint32
	return withoutPortScopedSettings(listener.AttachedPolicies, port, portScopedPolicy.AppliesToTCPFilterChain)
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
// attachment of a route that lost to another route attached to the same
// listener.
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
			AttachedPolicies: withoutValidListenerPolicies(attachedPolicies),
			ParentRef:        listenerRef,
		})
	}
	// sort vhosts, to make sure the resource is stable
	slices.SortFunc(virtualHosts, func(a, b *ir.VirtualHost) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return ir.HttpFilterChainIR{
		FilterChainCommon: ir.FilterChainCommon{
			FilterChainName: parentName,
			StatPrefix:      buildStatPrefix("http", httpFilterChain.parents[0].gatewayListener.Port),
		},
		AttachedPolicies: httpFilterChain.listenerPolicies(),
		Vhosts:           virtualHosts,
	}
}

// listenerPolicies returns the valid ListenerPolicies of all the Gateway listeners the chain serves.
//
// The other policies of a listener apply to its virtual hosts. A ListenerPolicy configures the
// connection: plain HTTP listeners on one port share one filter chain and connection manager,
// because nothing tells them apart until a request's Host is read and one connection can carry
// requests for several of them. A ListenerPolicy that targets one of them so applies to all of them,
// like a perPort entry. Each policy is listed once, in the order the policies of one listener are, so
// that which one wins a conflict does not depend on the order of the listeners.
func (httpFilterChain *httpFilterChain) listenerPolicies() ir.AttachedPolicies {
	var pols []ir.PolicyAtt
	for _, parent := range httpFilterChain.parents {
		for _, pol := range parent.attachedPolicies.Policies[listenerPolicyGK] {
			// A ListenerPolicy with errors stays with its listener, which it replaces with a 500 response.
			if len(pol.Errors) == 0 {
				pols = append(pols, pol)
			}
		}
	}
	if len(pols) == 0 {
		return ir.AttachedPolicies{}
	}
	// A policy that targets several of the listeners is listed once per listener, with a different
	// SectionName, which the sort uses last: keep the first.
	slices.SortStableFunc(pols, krtcollections.ComparePolicyAtts)
	seen := make(map[string]bool, len(pols))
	pols = slices.DeleteFunc(pols, func(pol ir.PolicyAtt) bool {
		if pol.PolicyRef == nil {
			// Not a policy object: nothing tells two of these apart, so keep them all.
			return false
		}
		id := pol.PolicyRef.ID()
		if seen[id] {
			return true
		}
		seen[id] = true
		return false
	})
	return ir.AttachedPolicies{Policies: map[schema.GroupKind][]ir.PolicyAtt{listenerPolicyGK: pols}}
}

// reportSharedPolicies marks, in their status, those of the chain's ListenerPolicies that apply to
// listeners they do not target: the policies that do not target every listener the chain serves.
func (httpFilterChain *httpFilterChain) reportSharedPolicies(reporter reports.Reporter, ancestorRef gwv1.ParentReference, policies []ir.PolicyAtt) {
	for _, pol := range policies {
		if pol.PolicyRef == nil {
			continue
		}
		id := pol.PolicyRef.ID()
		targets := func(parent httpFilterChainParent) bool {
			return slices.ContainsFunc(parent.attachedPolicies.Policies[listenerPolicyGK], func(attached ir.PolicyAtt) bool {
				return attached.PolicyRef != nil && attached.PolicyRef.ID() == id
			})
		}
		if !slices.ContainsFunc(httpFilterChain.parents, func(parent httpFilterChainParent) bool { return !targets(parent) }) {
			continue
		}
		reporter.Policy(reports.PolicyKey{
			Group:     pol.PolicyRef.Group,
			Kind:      pol.PolicyRef.Kind,
			Namespace: pol.PolicyRef.Namespace,
			Name:      pol.PolicyRef.Name,
		}, pol.Generation).AncestorRef(ancestorRef).SetAttachmentState(reports.PolicyAttachmentStateSharedPort)
	}
}

var listenerPolicyGK = wellknown.ListenerPolicyGVK.GroupKind()

// withoutValidListenerPolicies returns attached without its valid ListenerPolicies, which apply to
// the whole filter chain.
func withoutValidListenerPolicies(attached ir.AttachedPolicies) ir.AttachedPolicies {
	pols := attached.Policies[listenerPolicyGK]
	if len(pols) == 0 {
		return attached
	}
	// attached is shared with other translations: build a new map.
	out := ir.AttachedPolicies{Policies: maps.Clone(attached.Policies)}
	out.Policies[listenerPolicyGK] = slices.DeleteFunc(slices.Clone(pols), func(pol ir.PolicyAtt) bool {
		return len(pol.Errors) == 0
	})
	if len(out.Policies[listenerPolicyGK]) == 0 {
		delete(out.Policies, listenerPolicyGK)
	}
	return out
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
) (*ir.HttpFilterChainIR, error) {
	// process routes first, so any route related errors are reported on the httproute.
	routesByHost := map[string]routeutils.SortableRoutes{}
	buildRoutesPerHost(
		ctx,
		routesByHost,
		hfc.routesWithHosts,
		reporter,
	)

	var (
		virtualHostNames = map[string]bool{}
		virtualHosts     = []*ir.VirtualHost{}
	)
	for host, vhostRoutes := range routesByHost {
		slices.SortStableFunc(vhostRoutes, func(a, b *routeutils.SortableRoute) int {
			return a.CompareTo(b)
		})
		vhostName := makeVhostName(ctx, hfc.gatewayListenerName, host)
		if !virtualHostNames[vhostName] {
			virtualHostNames[vhostName] = true
			virtualHost := &ir.VirtualHost{
				Name:     vhostName,
				Hostname: host,
				Rules:    vhostRoutes.ToRoutes(),
			}
			virtualHosts = append(virtualHosts, virtualHost)
		}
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
		AttachedPolicies: withoutPortScopedSettings(hfc.attachedPolicies, uint32(hfc.listener.Port), portScopedPolicy.AppliesToHTTPFilterChain), //nolint:gosec // G115: Gateway listener port is int32, always positive, safe to convert to uint32
		Vhosts:           virtualHosts,
	}, nil
}

// portScopedPolicy is implemented by the IR of a policy that has settings Envoy applies to a whole
// port, whichever listener on the port the policy targets.
type portScopedPolicy interface {
	// PortScopedSettings returns the names of such settings the policy has for a listener on port.
	PortScopedSettings(port uint32) []string
	// WithoutPortScoped returns the policy without such settings.
	WithoutPortScoped() ir.PolicyIR
	// AppliesToHTTPFilterChain and AppliesToTCPFilterChain report whether the policy has any
	// setting that configures an HTTP or a TCP filter chain of a listener on port.
	AppliesToHTTPFilterChain(port uint32) bool
	AppliesToTCPFilterChain(port uint32) bool
}

// portScopedSettingsNotAppliedMsg is the message of the Accepted condition of a policy that targets
// an HTTPS, TLS or TCP listener and has port-scoped settings. It starts with their names.
const portScopedSettingsNotAppliedMsg = "%s not applied: such settings configure a whole port, and a policy that targets " +
	"an HTTPS, TLS or TCP listener by sectionName applies to that listener only. Set them in a policy that targets the " +
	"Gateway, under perPort to limit them to one port"

// reportPortScopedSettings reports, in their status, the valid ListenerPolicies in attached whose
// port-scoped settings are not applied. attached holds the policies that target an HTTPS, TLS or TCP
// listener on port. Unlike the filter chain of HTTP listeners, its filter chain does not have the
// port to itself, so the policy cannot configure the port.
func reportPortScopedSettings(reporter reports.Reporter, ancestorRef gwv1.ParentReference, port uint32, attached ir.AttachedPolicies) {
	for _, pol := range attached.Policies[listenerPolicyGK] {
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		if !ok || pol.PolicyRef == nil || len(pol.Errors) > 0 {
			continue
		}
		names := scoped.PortScopedSettings(port)
		if len(names) == 0 {
			continue
		}
		reporter.Policy(reports.PolicyKey{
			Group:     pol.PolicyRef.Group,
			Kind:      pol.PolicyRef.Kind,
			Namespace: pol.PolicyRef.Namespace,
			Name:      pol.PolicyRef.Name,
		}, pol.Generation).AncestorRef(ancestorRef).SetCondition(reports.PolicyCondition{
			Type:               string(shared.PolicyConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             string(shared.PolicyReasonPartiallyValid),
			Message:            fmt.Sprintf(portScopedSettingsNotAppliedMsg, strings.Join(names, ", ")),
			ObservedGeneration: pol.Generation,
		})
	}
}

// withoutPortScopedSettings returns attached as the filter chain of a listener that shares its port
// takes it: without the port-scoped settings of its valid ListenerPolicies, which are not applied
// and so must not win over other policies when the chain's policies are merged. A policy that has
// such settings and nothing for the chain, as applies reports, is left out.
func withoutPortScopedSettings(attached ir.AttachedPolicies, port uint32, applies func(portScopedPolicy, uint32) bool) ir.AttachedPolicies {
	pols := attached.Policies[listenerPolicyGK]
	hasPortScoped := func(pol ir.PolicyAtt) (portScopedPolicy, bool) {
		scoped, ok := pol.PolicyIr.(portScopedPolicy)
		return scoped, ok && len(pol.Errors) == 0 && len(scoped.PortScopedSettings(port)) > 0
	}
	if !slices.ContainsFunc(pols, func(pol ir.PolicyAtt) bool { _, ok := hasPortScoped(pol); return ok }) {
		return attached
	}
	chainPols := make([]ir.PolicyAtt, 0, len(pols))
	for _, pol := range pols {
		if scoped, ok := hasPortScoped(pol); ok {
			if !applies(scoped, port) {
				continue
			}
			pol.PolicyIr = scoped.WithoutPortScoped()
		}
		chainPols = append(chainPols, pol)
	}
	// attached is shared with other translations: build a new map.
	out := ir.AttachedPolicies{Policies: maps.Clone(attached.Policies)}
	if len(chainPols) == 0 {
		delete(out.Policies, listenerPolicyGK)
	} else {
		out.Policies[listenerPolicyGK] = chainPols
	}
	return out
}

func buildRoutesPerHost(
	ctx context.Context,
	routesByHost map[string]routeutils.SortableRoutes,
	routes []*query.RouteInfo,
	reporter reports.Reporter,
) {
	buildRoutesPerHostWithHostnamesFilter(ctx, routesByHost, routes, reporter, nil)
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
	}
	if len(refs) == 0 {
		return nil
	}
	return &clientCertSource{name: "ListenerPolicy", refs: refs, require: require}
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
