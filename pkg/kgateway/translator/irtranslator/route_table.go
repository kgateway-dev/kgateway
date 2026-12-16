package irtranslator

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	"k8s.io/apimachinery/pkg/types"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	apiannotations "github.com/kgateway-dev/kgateway/v2/api/annotations"
	apisettings "github.com/kgateway-dev/kgateway/v2/api/settings"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/wellknown"
	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	routeTableVhostReplacedMessage = "virtual host was replaced with a 500 direct response"
	routeTableRouteRemovedMessage  = "route was removed by route validation"
	routeTableNoActionMessage      = "route has no action"
)

// routeTableRecorder collects what one Gateway translation programmed and builds
// the Gateway's route table from it.
type routeTableRecorder struct {
	gateway types.NamespacedName
	mode    apisettings.RouteTableMode
	configs []*routeConfigRecorder
}

// newRouteTableRecorder returns nil when mode records nothing. Every recorder method
// accepts a nil receiver, so translation code calls them unconditionally.
func newRouteTableRecorder(gw ir.GatewayIR, mode apisettings.RouteTableMode) *routeTableRecorder {
	if mode != apisettings.RouteTableAnnotated && mode != apisettings.RouteTableAll {
		return nil
	}
	return &routeTableRecorder{
		gateway: types.NamespacedName{
			Namespace: gw.SourceObject.GetNamespace(),
			Name:      gw.SourceObject.GetName(),
		},
		mode: mode,
	}
}

// routeConfig starts recording one RouteConfiguration. listener is the listener the
// filter chain serves alone, or nil for a chain that merges several listeners.
func (r *routeTableRecorder) routeConfig(name string, listener *ir.Listener) *routeConfigRecorder {
	if r == nil {
		return nil
	}
	c := &routeConfigRecorder{
		name:     name,
		mode:     r.mode,
		listener: listener,
		outcomes: map[*envoyroutev3.Route]routeOutcome{},
	}
	r.configs = append(r.configs, c)
	return c
}

// routeConfigRecorder records one RouteConfiguration while it is translated.
type routeConfigRecorder struct {
	name     string
	mode     apisettings.RouteTableMode
	listener *ir.Listener

	// policies are the policies applied at RouteConfiguration scope.
	policies []ir.RouteTablePolicy
	replaced bool
	message  string

	vhosts []*recordedVhost
	// vhost and route are the virtual host and route being translated.
	vhost *recordedVhost
	route *recordedRoute

	// outcomes holds what finalizeRoute decided for an Envoy route.
	outcomes map[*envoyroutev3.Route]routeOutcome
	// lastDropMessage is the reason the route being translated was dropped.
	lastDropMessage string

	final *envoyroutev3.RouteConfiguration
}

type recordedVhost struct {
	in       *ir.VirtualHost
	out      *envoyroutev3.VirtualHost
	policies []ir.RouteTablePolicy
	replaced bool
	message  string
	// routes holds every route of the virtual host, in translation order. Routes
	// that are not recorded are kept for the shadowing check.
	routes []*recordedRoute
}

type recordedRoute struct {
	in ir.HttpRouteRuleMatchIR
	// recorded is false for a route that gets no entry in the route table.
	recorded bool
	// out is nil when translation produced no Envoy route.
	out      *envoyroutev3.Route
	policies []ir.RouteTablePolicy
	message  string

	// final is the route as it is in the virtual host sent to the proxy, and order is
	// its position there. Both are nil when the route is not in it. build sets them.
	final *envoyroutev3.Route
	order *int
	// shadowedBy is an earlier route of the virtual host that matches every request
	// this route would. build sets it.
	shadowedBy *recordedRoute
}

type routeOutcome struct {
	replaced bool
	message  string
}

// beginVhost starts recording a virtual host.
func (c *routeConfigRecorder) beginVhost(in *ir.VirtualHost) {
	if c == nil {
		return
	}
	c.vhost = &recordedVhost{in: in}
	c.vhosts = append(c.vhosts, c.vhost)
}

// endVhost records the Envoy virtual host that translation produced.
func (c *routeConfigRecorder) endVhost(out *envoyroutev3.VirtualHost) {
	if c == nil || c.vhost == nil {
		return
	}
	c.vhost.out = out
	c.vhost = nil
}

// replaceVhost records that the virtual host being translated was replaced.
func (c *routeConfigRecorder) replaceVhost(message string) {
	if c == nil || c.vhost == nil {
		return
	}
	c.vhost.replaced = true
	c.vhost.message = message
	c.vhost = nil
}

// replaceValidatedVhost records that validation replaced an already translated virtual host.
func (c *routeConfigRecorder) replaceValidatedVhost(in *ir.VirtualHost, message string) {
	if c == nil || in == nil {
		return
	}
	for _, v := range c.vhosts {
		if v.in == in {
			v.replaced = true
			v.message = message
		}
	}
}

// replace records that the whole RouteConfiguration was replaced.
func (c *routeConfigRecorder) replace(message string) {
	if c == nil {
		return
	}
	c.replaced = true
	c.message = message
}

// beginRoute starts tracking a route of the current virtual host. Delegating
// parents, routes without a source HTTPRoute and, in annotated mode, routes without
// the annotation are tracked but not recorded.
func (c *routeConfigRecorder) beginRoute(in ir.HttpRouteRuleMatchIR) {
	if c == nil || c.vhost == nil {
		return
	}
	c.lastDropMessage = ""
	recorded := !in.Delegates && in.Parent != nil &&
		(c.mode == apisettings.RouteTableAll || routeTableAnnotated(in))
	c.route = &recordedRoute{in: in, recorded: recorded}
}

// endRoute records the Envoy route that translation produced, or nil when the route
// was dropped.
func (c *routeConfigRecorder) endRoute(out *envoyroutev3.Route) {
	if c == nil || c.vhost == nil || c.route == nil {
		return
	}
	c.route.out = out
	if out == nil {
		c.route.message = c.lastDropMessage
	}
	c.vhost.routes = append(c.vhost.routes, c.route)
	c.route = nil
}

// addRoutePolicies records the policies of one kind applied to the current route.
func (c *routeConfigRecorder) addRoutePolicies(pols []ir.PolicyAtt, origins ir.MergeOrigins) {
	if c == nil || c.route == nil || !c.route.recorded {
		return
	}
	c.route.policies = appendRouteTablePolicies(c.route.policies, pols, origins)
}

// addVhostPolicies records the policies of one kind applied to the current virtual host.
func (c *routeConfigRecorder) addVhostPolicies(pols []ir.PolicyAtt, origins ir.MergeOrigins) {
	if c == nil || c.vhost == nil {
		return
	}
	c.vhost.policies = appendRouteTablePolicies(c.vhost.policies, pols, origins)
}

// addPolicies records the policies of one kind applied to the RouteConfiguration.
func (c *routeConfigRecorder) addPolicies(pols []ir.PolicyAtt, origins ir.MergeOrigins) {
	if c == nil {
		return
	}
	c.policies = appendRouteTablePolicies(c.policies, pols, origins)
}

// routeDropped records that an Envoy route was dropped.
func (c *routeConfigRecorder) routeDropped(out *envoyroutev3.Route, message string) {
	if c == nil {
		return
	}
	c.lastDropMessage = message
	if out != nil {
		c.outcomes[out] = routeOutcome{message: message}
	}
}

// routeReplaced records that an Envoy route was replaced with a 500 direct response.
func (c *routeConfigRecorder) routeReplaced(out *envoyroutev3.Route, message string) {
	if c == nil || out == nil {
		return
	}
	c.outcomes[out] = routeOutcome{replaced: true, message: message}
}

// finish records the RouteConfiguration that will be sent to the proxy.
func (c *routeConfigRecorder) finish(cfg *envoyroutev3.RouteConfiguration) {
	if c == nil {
		return
	}
	c.final = cfg
}

// routeTableAnnotated reports whether the route, or a route that delegates to it,
// asks to be recorded.
func routeTableAnnotated(in ir.HttpRouteRuleMatchIR) bool {
	for cur := &in; cur != nil; cur = cur.DelegatingParent {
		if cur.Parent == nil || cur.Parent.SourceObject == nil {
			continue
		}
		if strings.EqualFold(cur.Parent.SourceObject.GetAnnotations()[apiannotations.RouteTable], "true") {
			return true
		}
	}
	return false
}

// appendRouteTablePolicies converts the policies of one kind, in priority order. For
// a kind that merges and reports merge origins, a policy is listed only when it
// supplied a field to the merged result or has an error.
func appendRouteTablePolicies(out []ir.RouteTablePolicy, pols []ir.PolicyAtt, origins ir.MergeOrigins) []ir.RouteTablePolicy {
	for _, pol := range pols {
		// Identify the policy and the merged fields it supplied.
		policy := ir.RouteTablePolicy{Ref: ir.RouteTableObjectRef{
			Group: pol.GroupKind.Group,
			Kind:  pol.GroupKind.Kind,
		}}
		if ref := pol.PolicyRef; ref != nil {
			policy.Ref = ir.RouteTableObjectRef{
				Group:       ref.Group,
				Kind:        ref.Kind,
				Namespace:   ref.Namespace,
				Name:        ref.Name,
				SectionName: ref.SectionName,
			}
			id := ref.ID()
			for field, refs := range origins {
				if refs.Has(id) {
					policy.Fields = append(policy.Fields, field)
				}
			}
			slices.Sort(policy.Fields)
		}
		if len(pol.Errors) > 0 {
			policy.Error = errors.Join(pol.Errors...).Error()
		}

		// Skip a policy that every merged field overrode, and exact repeats.
		if len(origins) > 0 && len(policy.Fields) == 0 && policy.Error == "" {
			continue
		}
		if slices.ContainsFunc(out, func(p ir.RouteTablePolicy) bool { return reflect.DeepEqual(p, policy) }) {
			continue
		}
		out = append(out, policy)
	}
	return out
}

// build assembles the route table. It returns a table with no servers and no routes
// when nothing was recorded.
func (r *routeTableRecorder) build() *ir.GatewayRouteTable {
	if r == nil {
		return nil
	}
	table := &ir.GatewayRouteTable{Gateway: r.gateway}
	routeIndex := map[string]int{}

	for _, c := range r.configs {
		// Index the virtual hosts that are in the RouteConfiguration sent to the proxy.
		finalVhosts := map[*envoyroutev3.VirtualHost]struct{}{}
		for _, vh := range c.final.GetVirtualHosts() {
			finalVhosts[vh] = struct{}{}
		}

		for _, v := range c.vhosts {
			// Decide whether the server still serves its own routes.
			server := c.server(v)
			if _, ok := finalVhosts[v.out]; !ok && !server.Replaced {
				server.Replaced = true
				server.Message = routeTableVhostReplacedMessage
			}
			final := newFinalRoutes(v.out)

			// Find each route's position on a server that serves its own routes, and
			// the routes that an earlier route shadows.
			if !server.Replaced {
				setRouteOrder(v.routes, final)
				markShadowedRoutes(v.routes)
			}

			// Add each recorded route's outcome on this server.
			used := false
			for _, rr := range v.routes {
				if !rr.recorded {
					continue
				}
				match := c.match(rr, server, final)
				addRouteTableMatch(table, routeIndex, rr, match)
				used = true
			}
			if used {
				table.Servers = append(table.Servers, server)
			}
		}
	}

	sortRouteTable(table)
	return table
}

// server describes the listener and hostname a recorded virtual host stands for.
func (c *routeConfigRecorder) server(v *recordedVhost) ir.RouteTableServer {
	// HTTPS virtual hosts do not carry their listener; the filter chain does.
	listener := v.in.ParentRef
	if listener.Parent == nil && c.listener != nil {
		listener = *c.listener
	}

	hostname := v.in.Hostname
	if hostname == "" {
		hostname = "*"
	}
	server := ir.RouteTableServer{
		Name:     c.name + "~" + v.in.Name,
		Listener: routeTableListenerRef(listener),
		Hostname: hostname,
		Port:     int32(listener.Port),
		Protocol: string(listener.Protocol),
	}
	server.Policies = append(server.Policies, v.policies...)
	for _, p := range c.policies {
		if !slices.ContainsFunc(server.Policies, func(o ir.RouteTablePolicy) bool { return reflect.DeepEqual(o, p) }) {
			server.Policies = append(server.Policies, p)
		}
	}

	switch {
	case c.replaced:
		server.Replaced = true
		server.Message = c.message
	case v.replaced:
		server.Replaced = true
		server.Message = v.message
	}
	return server
}

func routeTableListenerRef(listener ir.Listener) ir.RouteTableObjectRef {
	ref := ir.RouteTableObjectRef{SectionName: string(listener.Name)}
	switch parent := listener.Parent.(type) {
	case nil:
		return ref
	case *gwv1.Gateway:
		ref.Group = wellknown.GatewayGVK.Group
		ref.Kind = wellknown.GatewayGVK.Kind
		ref.Namespace = parent.GetNamespace()
		ref.Name = parent.GetName()
	default:
		// A ListenerSet, or a downstream kind that plays the same role.
		ref.Namespace = parent.GetNamespace()
		ref.Name = parent.GetName()
		ancestor := listener.PolicyAncestorRef
		if ancestor.Group != nil && ancestor.Kind != nil {
			ref.Group = string(*ancestor.Group)
			ref.Kind = string(*ancestor.Kind)
		} else {
			gvk := parent.GetObjectKind().GroupVersionKind()
			ref.Group = gvk.Group
			ref.Kind = gvk.Kind
		}
	}
	return ref
}

// finalRoutes indexes the routes of a virtual host that is sent to the proxy.
type finalRoutes struct {
	// position is the index of each route in the virtual host.
	position map[*envoyroutev3.Route]int
	byName   map[string]*envoyroutev3.Route
}

func newFinalRoutes(vhost *envoyroutev3.VirtualHost) finalRoutes {
	final := finalRoutes{
		position: map[*envoyroutev3.Route]int{},
		byName:   map[string]*envoyroutev3.Route{},
	}
	duplicate := map[string]struct{}{}
	for i, route := range vhost.GetRoutes() {
		final.position[route] = i
		name := route.GetName()
		if _, ok := final.byName[name]; ok {
			duplicate[name] = struct{}{}
		}
		final.byName[name] = route
	}
	for name := range duplicate {
		delete(final.byName, name)
	}
	return final
}

// find returns the route as it is sent to the proxy. A plugin may have replaced the
// route object, in which case it is found by its name when that name is unique.
func (f finalRoutes) find(route *envoyroutev3.Route) *envoyroutev3.Route {
	if _, ok := f.position[route]; ok {
		return route
	}
	if name := route.GetName(); name != "" {
		return f.byName[name]
	}
	return nil
}

// match describes what the proxy does with one recorded route on one server.
func (c *routeConfigRecorder) match(rr *recordedRoute, server ir.RouteTableServer, final finalRoutes) ir.RouteTableMatch {
	match := ir.RouteTableMatch{
		MatchIndex: rr.in.SpecMatchIndex,
		Match:      rr.in.Match,
		Servers:    []ir.RouteTableMatchServer{{Name: server.Name, Order: rr.order}},
	}

	// A replaced server answers every request with a 500.
	if server.Replaced {
		match.Action = ir.RouteTableActionReplaced
		match.Message = server.Message
		return match
	}

	// The route was dropped during translation or by validation.
	if rr.out == nil {
		match.Action = ir.RouteTableActionDropped
		match.Message = rr.message
		return match
	}
	out := final.find(rr.out)
	if out == nil {
		match.Action = ir.RouteTableActionDropped
		match.Message = c.outcomes[rr.out].message
		if match.Message == "" {
			match.Message = routeTableRouteRemovedMessage
		}
		return match
	}

	// The route is programmed but an earlier route takes all of its requests.
	if by := rr.shadowedBy; by != nil {
		match.Action = ir.RouteTableActionShadowed
		match.Message = ir.RouteTableShadowedMessage
		match.ShadowedBy = &ir.RouteTableMatchRef{
			Route:      routeTableRouteRef(by.in.Parent),
			RuleIndex:  by.in.SpecRuleIndex,
			MatchIndex: by.in.SpecMatchIndex,
		}
		return match
	}

	// The route is programmed. Read its action back from the Envoy route.
	if outcome := c.outcomes[out]; outcome.replaced && out.GetDirectResponse() != nil {
		match.Action = ir.RouteTableActionReplaced
		match.Message = outcome.message
		return match
	}
	switch {
	case out.GetRoute() != nil:
		match.Action = ir.RouteTableActionForward
		match.Rewrite = routeTableRewrite(out.GetRoute())
	case out.GetRedirect() != nil:
		match.Action = ir.RouteTableActionRedirect
	case out.GetDirectResponse() != nil:
		match.Action = ir.RouteTableActionDirectResponse
	default:
		match.Action = ir.RouteTableActionReplaced
		match.Message = routeTableNoActionMessage
	}
	return match
}

// routeTableRewrite reads the URL rewrite of a route action, expressed in Gateway API
// terms where the Envoy rewrite is one a Gateway API filter produces.
func routeTableRewrite(action *envoyroutev3.RouteAction) *ir.RouteTableRewrite {
	var rewrite ir.RouteTableRewrite

	// Path rewrite.
	if prefix := action.GetPrefixRewrite(); prefix != "" {
		rewrite.PathType = ir.RouteTableRewriteReplacePrefixMatch
		rewrite.PathValue = prefix
	} else if regex := action.GetRegexRewrite(); regex != nil {
		pattern := regex.GetPattern().GetRegex()
		substitution := regex.GetSubstitution()
		switch {
		case pattern == ".*":
			rewrite.PathType = ir.RouteTableRewriteReplaceFullPath
			rewrite.PathValue = substitution
		case substitution == "/" && strings.HasPrefix(pattern, "^") && strings.HasSuffix(pattern, `\/*`):
			rewrite.PathType = ir.RouteTableRewriteReplacePrefixMatch
			rewrite.PathValue = "/"
		default:
			rewrite.PathType = ir.RouteTableRewriteRegexReplace
			rewrite.RegexPattern = pattern
			rewrite.RegexSubstitution = substitution
		}
	}

	// Host rewrite.
	rewrite.Hostname = action.GetHostRewriteLiteral()

	if rewrite == (ir.RouteTableRewrite{}) {
		return nil
	}
	return &rewrite
}

// addRouteTableMatch adds a match to the table entry for its rule and delegation
// chain, creating the entry on first use. A match with the same outcome on another
// server is folded into the existing match.
func addRouteTableMatch(table *ir.GatewayRouteTable, routeIndex map[string]int, rr *recordedRoute, match ir.RouteTableMatch) {
	// Find or create the entry for this rule and chain.
	chain := routeTableChain(rr.in)
	key := routeTableRouteKey(rr.in, chain)
	idx, ok := routeIndex[key]
	if !ok {
		idx = len(table.Routes)
		routeIndex[key] = idx
		table.Routes = append(table.Routes, ir.RouteTableRoute{
			Route:     routeTableRouteRef(rr.in.Parent),
			RouteUID:  routeTableRouteUID(rr.in.Parent),
			RuleIndex: rr.in.SpecRuleIndex,
			RuleName:  rr.in.RuleName,
			Chain:     chain,
			Backends:  routeTableBackends(rr.in),
			Policies:  rr.policies,
		})
	}
	route := &table.Routes[idx]

	// Fold into a match that differs only in its servers.
	for i := range route.Matches {
		existing := &route.Matches[i]
		if existing.MatchIndex == match.MatchIndex &&
			existing.Action == match.Action &&
			existing.Message == match.Message &&
			reflect.DeepEqual(existing.Rewrite, match.Rewrite) &&
			reflect.DeepEqual(existing.ShadowedBy, match.ShadowedBy) &&
			reflect.DeepEqual(existing.Match, match.Match) {
			for _, server := range match.Servers {
				if !slices.ContainsFunc(existing.Servers, func(s ir.RouteTableMatchServer) bool { return s.Name == server.Name }) {
					existing.Servers = append(existing.Servers, server)
				}
			}
			return
		}
	}
	route.Matches = append(route.Matches, match)
}

func routeTableRouteUID(route *ir.HttpRouteIR) types.UID {
	if route == nil || route.SourceObject == nil {
		return ""
	}
	return route.SourceObject.GetUID()
}

func routeTableRouteRef(route *ir.HttpRouteIR) ir.RouteTableObjectRef {
	if route == nil {
		return ir.RouteTableObjectRef{}
	}
	return ir.RouteTableObjectRef{
		Group:     route.Group,
		Kind:      route.Kind,
		Namespace: route.Namespace,
		Name:      route.Name,
	}
}

// routeTableChain lists the delegating parents of a route, starting from the route
// attached to the listener.
func routeTableChain(in ir.HttpRouteRuleMatchIR) []ir.RouteTableHop {
	var chain []ir.RouteTableHop
	for parent := in.DelegatingParent; parent != nil; parent = parent.DelegatingParent {
		chain = append(chain, ir.RouteTableHop{
			Route:      routeTableRouteRef(parent.Parent),
			RuleIndex:  parent.SpecRuleIndex,
			RuleName:   parent.RuleName,
			MatchIndex: parent.SpecMatchIndex,
		})
	}
	slices.Reverse(chain)
	return chain
}

func routeTableRouteKey(in ir.HttpRouteRuleMatchIR, chain []ir.RouteTableHop) string {
	var b strings.Builder
	ref := routeTableRouteRef(in.Parent)
	fmt.Fprintf(&b, "%s/%s/%s/%s/%d", ref.Group, ref.Kind, ref.Namespace, ref.Name, in.SpecRuleIndex)
	for _, hop := range chain {
		fmt.Fprintf(&b, "|%s/%s/%s/%s/%d/%d", hop.Route.Group, hop.Route.Kind, hop.Route.Namespace, hop.Route.Name, hop.RuleIndex, hop.MatchIndex)
	}
	return b.String()
}

func routeTableBackends(in ir.HttpRouteRuleMatchIR) []ir.RouteTableBackend {
	var backends []ir.RouteTableBackend
	for _, b := range in.Backends {
		backend := ir.RouteTableBackend{Weight: b.Backend.Weight}
		if obj := b.Backend.BackendObject; obj != nil {
			src := obj.GetObjectSource()
			backend.Ref = ir.RouteTableObjectRef{
				Group:     src.Group,
				Kind:      src.Kind,
				Namespace: src.Namespace,
				Name:      src.Name,
			}
			backend.Port = obj.GetPort()
		}
		if b.Backend.Err != nil {
			backend.Error = b.Backend.Err.Error()
		}
		backends = append(backends, backend)
	}
	return backends
}

// sortRouteTable orders the table so that two translations of the same input are equal.
// The order the proxy evaluates matches in is each match's Order on a server.
func sortRouteTable(table *ir.GatewayRouteTable) {
	slices.SortFunc(table.Servers, func(a, b ir.RouteTableServer) int {
		return cmp.Compare(a.Name, b.Name)
	})
	compareServers := func(a, b ir.RouteTableMatchServer) int {
		return cmp.Compare(a.Name, b.Name)
	}
	for i := range table.Routes {
		route := &table.Routes[i]
		for j := range route.Matches {
			slices.SortFunc(route.Matches[j].Servers, compareServers)
		}
		slices.SortStableFunc(route.Matches, func(a, b ir.RouteTableMatch) int {
			return cmp.Or(
				cmp.Compare(a.MatchIndex, b.MatchIndex),
				slices.CompareFunc(a.Servers, b.Servers, compareServers),
			)
		})
	}
	slices.SortStableFunc(table.Routes, func(a, b ir.RouteTableRoute) int {
		return cmp.Or(
			cmp.Compare(a.Route.Namespace, b.Route.Namespace),
			cmp.Compare(a.Route.Name, b.Route.Name),
			cmp.Compare(a.RuleIndex, b.RuleIndex),
			cmp.Compare(routeTableChainKey(a.Chain), routeTableChainKey(b.Chain)),
		)
	})
}

func routeTableChainKey(chain []ir.RouteTableHop) string {
	var b strings.Builder
	for _, hop := range chain {
		fmt.Fprintf(&b, "|%s/%s/%d/%d", hop.Route.Namespace, hop.Route.Name, hop.RuleIndex, hop.MatchIndex)
	}
	return b.String()
}
